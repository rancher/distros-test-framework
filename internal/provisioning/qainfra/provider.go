package qainfra

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

const (
	providerAWS     = "aws"
	providerVsphere = "vsphere"
)

// vsphereMaxVMNameLen is the DNS-label limit the qa-infra module enforces on each full VM name.
const vsphereMaxVMNameLen = 63

var vsphereHostnamePrefixRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

func isVsphere(provider string) bool {
	return strings.EqualFold(strings.TrimSpace(provider), providerVsphere)
}

// rootTemplateDir returns the dir holding the main.tf/variables.tf templates; AWS keeps the original path.
func rootTemplateDir(rootDir, provider string) string {
	base := filepath.Join(rootDir, "infrastructure", "qainfra")
	if isVsphere(provider) {
		return filepath.Join(base, providerVsphere)
	}

	return base
}

// validateProviderSupport rejects features the selected provider module cannot honor, before any resource exists.
func validateProviderSupport(config *driver.InfraConfig) error {
	if !isVsphere(config.QAInfraProvider) {
		return nil
	}

	var unsupported []string
	if config.InfraProvisioner != nil && config.InfraProvisioner.AirgapSetup {
		unsupported = append(unsupported, "airgap")
	}
	if strings.EqualFold(envOr("DATASTORE_TYPE", "datastore_type"), "external") {
		unsupported = append(unsupported, "external datastore (DATASTORE_TYPE=external)")
	}
	if strings.EqualFold(os.Getenv("CREATE_EIP"), "true") {
		unsupported = append(unsupported, "CREATE_EIP")
	}
	if strings.EqualFold(os.Getenv("QA_INFRA_WORKER_NESTED"), "true") {
		unsupported = append(unsupported, "nested virtualization (QA_INFRA_WORKER_NESTED)")
	}

	srcTFVars := ""
	if config.InfraProvisioner != nil {
		srcTFVars = filepath.Join(config.InfraProvisioner.RootDir, "infrastructure", "qainfra", "vars.tfvars")
	}
	windows, err := windowsRequested(srcTFVars)
	if err != nil {
		return err
	}
	if windows {
		unsupported = append(unsupported, "windows nodes")
	}

	if len(unsupported) > 0 {
		return fmt.Errorf("QA_INFRA_PROVIDER=%s does not support: %s", providerVsphere, strings.Join(unsupported, ", "))
	}

	return nil
}

// vsphereEnvOverrides maps runtime env to module inputs; credentials are deliberately absent
// because the provider reads VSPHERE_SERVER/USER/PASSWORD from the environment itself.
var vsphereEnvOverrides = []struct{ env, tfKey string }{
	{"VSPHERE_DATACENTER", "vsphere_datacenter"},
	{"VSPHERE_COMPUTE_CLUSTER", "vsphere_compute_cluster"},
	{"VSPHERE_DATASTORE", "vsphere_datastore"},
	{"VSPHERE_NETWORK", "vsphere_network"},
	{"VSPHERE_TEMPLATE", "vsphere_template"},
	{"VSPHERE_FIRMWARE", "vsphere_firmware"},
	{"VSPHERE_FOLDER", "vsphere_folder"},
	{"VSPHERE_NUM_CPUS", "num_cpus"},
	{"VSPHERE_MEMORY_MB", "memory_mb"},
	{"VSPHERE_DISK_SIZE_GB", "disk_size_gb"},
}

// vsphereNumericKeys are written unquoted and must be positive (disk_size_gb may be 0 = template size).
var vsphereNumericKeys = map[string]bool{"num_cpus": true, "memory_mb": true, "disk_size_gb": true}

func vsphereHostnamePrefix(resourceName, product, uniqueID string) (string, error) {
	prefix := strings.ToLower(fmt.Sprintf("dsf-%s-%s-%s", resourceName, product, uniqueID))
	if !vsphereHostnamePrefixRE.MatchString(prefix) {
		return "", fmt.Errorf("vsphere_hostname_prefix %q must be lowercase alphanumerics and hyphens; "+
			"check RESOURCE_NAME (%q)", prefix, resourceName)
	}

	return prefix, nil
}

// vsphereNodeNameTail returns the longest "-<roles>-<index>" part of a node name, as the module computes it.
// Without env-defined nodes the tfvars topology is unknown, so assume the worst-case role group.
func vsphereNodeNameTail() int {
	const masterName = len("master")
	worst := len("etcd-cp-worker") + 1 + 2

	nodesJSON, err := buildNodesTFVar()
	if err != nil || nodesJSON == "" {
		return worst
	}

	var entries []nodeEntry
	if json.Unmarshal([]byte(nodesJSON), &entries) != nil {
		return worst
	}

	longest := masterName
	for _, e := range entries {
		if e.Count <= 0 {
			continue
		}
		n := len(strings.Join(e.Role, "-")) + 1 + len(strconv.Itoa(e.Count-1))
		longest = max(longest, n)
	}

	return longest
}

// validateVsphereVMNameLen fails before apply when the longest generated VM name exceeds the module's limit.
func validateVsphereVMNameLen(prefix string) error {
	longest := len(prefix) + 1 + vsphereNodeNameTail()
	if longest > vsphereMaxVMNameLen {
		return fmt.Errorf("vsphere VM names reach %d chars (prefix %q + role/index), above the %d-char limit; "+
			"shorten RESOURCE_NAME", longest, prefix, vsphereMaxVMNameLen)
	}

	return nil
}

// configureVsphereTFVars writes run-specific values and env overrides into the vSphere vars.tfvars.
func configureVsphereTFVars(config *driver.InfraConfig) error {
	path := config.InfraProvisioner.Terraform.TFVarsPath

	prefix, err := vsphereHostnamePrefix(config.ResourceName, config.Product, config.InfraProvisioner.UniqueID)
	if err != nil {
		return err
	}

	if lenErr := validateVsphereVMNameLen(prefix); lenErr != nil {
		return lenErr
	}

	strVars := []struct{ key, value string }{
		{"vsphere_hostname_prefix", prefix},
		{"public_ssh_key", config.Cluster.SSH.PubKeyPath},
		{"private_ssh_key", config.Cluster.SSH.PrivKeyPath},
		{"run_id", config.InfraProvisioner.RunID},
		{"qa_infra_sha", config.InfraProvisioner.QAInfraSHA},
		{"arch", normalizeArch(config.Cluster.Config.Arch)},
		{"ssh_user", config.Cluster.SSH.User},
	}
	for _, v := range strVars {
		if v.value == "" {
			continue
		}
		if setErr := setOrAppendTFVar(path, v.key, v.value); setErr != nil {
			return fmt.Errorf("set %s in tfvars: %w", v.key, setErr)
		}
	}

	return threadVsphereEnvIntoTFVars(path)
}

func threadVsphereEnvIntoTFVars(path string) error {
	for _, o := range vsphereEnvOverrides {
		value := strings.TrimSpace(os.Getenv(o.env))
		if value == "" {
			continue
		}
		if !vsphereNumericKeys[o.tfKey] {
			if err := setOrAppendTFVar(path, o.tfKey, value); err != nil {
				return fmt.Errorf("set %s in tfvars: %w", o.tfKey, err)
			}

			continue
		}

		n, err := strconv.Atoi(value)
		if err != nil || n < 0 || (n == 0 && o.tfKey != "disk_size_gb") {
			return fmt.Errorf("%s must be a positive integer, got %q", o.env, value)
		}
		if err = setOrAppendTFVarRaw(path, o.tfKey, strconv.Itoa(n)); err != nil {
			return fmt.Errorf("set %s in tfvars: %w", o.tfKey, err)
		}
	}

	return nil
}
