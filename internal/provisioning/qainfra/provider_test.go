package qainfra

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

const repoRoot = "../../.."

func vsphereConfig(t *testing.T, tfvars string) *driver.InfraConfig {
	t.Helper()
	clearRuntimeEnvs(t)
	for _, k := range []string{
		"CREATE_EIP", "QA_INFRA_WORKER_NESTED", "no_of_windows_worker_nodes", "NO_OF_WINDOWS_WORKER_NODES",
		"VSPHERE_DATACENTER", "VSPHERE_COMPUTE_CLUSTER", "VSPHERE_DATASTORE", "VSPHERE_NETWORK",
		"VSPHERE_TEMPLATE", "VSPHERE_FIRMWARE", "VSPHERE_FOLDER", "VSPHERE_NUM_CPUS",
		"VSPHERE_MEMORY_MB", "VSPHERE_DISK_SIZE_GB", "VSPHERE_SERVER", "VSPHERE_USER", "VSPHERE_PASSWORD",
	} {
		t.Setenv(k, "")
	}

	root := t.TempDir()
	tfDir := filepath.Join(root, "infrastructure", "qainfra")
	if err := os.MkdirAll(tfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tfDir, "vars.tfvars"), []byte(tfvars), 0o644); err != nil {
		t.Fatal(err)
	}
	varsPath := filepath.Join(t.TempDir(), "vars.tfvars")
	if err := os.WriteFile(varsPath, []byte(tfvars), 0o644); err != nil {
		t.Fatal(err)
	}

	return &driver.InfraConfig{
		QAInfraProvider: "vsphere",
		Product:         "rke2",
		ResourceName:    "Smoke1",
		Cluster: &driver.Cluster{
			SSH:    driver.SSHConfig{User: "ubuntu", PrivKeyPath: "/keys/id", PubKeyPath: "/tmp/id.pub"},
			Config: driver.Config{Arch: "arm64"},
		},
		InfraProvisioner: &driver.InfraProvisionerConfig{
			RootDir:    root,
			UniqueID:   "abcde",
			RunID:      "run-1",
			QAInfraSHA: "0123456789012345678901234567890123456789",
			Terraform:  driver.Terraform{TFVarsPath: varsPath},
		},
	}
}

func TestRootTemplateDirSelectsByProvider(t *testing.T) {
	aws := filepath.Join("root", "infrastructure", "qainfra")
	for provider, want := range map[string]string{
		"aws":     aws,
		"":        aws,
		"vsphere": filepath.Join(aws, "vsphere"),
		"VSphere": filepath.Join(aws, "vsphere"),
	} {
		if got := rootTemplateDir("root", provider); got != want {
			t.Errorf("rootTemplateDir(%q) = %q; want %q", provider, got, want)
		}
	}
}

func TestValidateProviderSupportRejectsUnsupportedVsphereFeatures(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(t *testing.T, cfg *driver.InfraConfig)
		wanted string
	}{
		{"airgap", func(_ *testing.T, c *driver.InfraConfig) { c.InfraProvisioner.AirgapSetup = true }, "airgap"},
		{"external datastore", func(t *testing.T, _ *driver.InfraConfig) { t.Setenv("DATASTORE_TYPE", "external") }, "external datastore"},
		{"eip", func(t *testing.T, _ *driver.InfraConfig) { t.Setenv("CREATE_EIP", "true") }, "CREATE_EIP"},
		{"nested", func(t *testing.T, _ *driver.InfraConfig) { t.Setenv("QA_INFRA_WORKER_NESTED", "true") }, "nested"},
		{"windows env", func(t *testing.T, _ *driver.InfraConfig) { t.Setenv("no_of_windows_worker_nodes", "1") }, "windows"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := vsphereConfig(t, "")
			tc.setup(t, cfg)
			err := validateProviderSupport(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.wanted) {
				t.Fatalf("error = %v; want it to mention %q", err, tc.wanted)
			}
		})
	}
}

func TestValidateProviderSupportRejectsWindowsInTFVars(t *testing.T) {
	cfg := vsphereConfig(t, "nodes = [\n  { count = 1, role = [\"worker\"], os = \"windows\" },\n]\n")
	if err := validateProviderSupport(cfg); err == nil || !strings.Contains(err.Error(), "windows") {
		t.Fatalf("error = %v; want windows rejection", err)
	}
}

func TestValidateProviderSupportAcceptsLinuxVsphereAndIgnoresAWS(t *testing.T) {
	cfg := vsphereConfig(t, "nodes = [\n  { count = 1, role = [\"etcd\", \"cp\"] },\n]\n")
	if err := validateProviderSupport(cfg); err != nil {
		t.Fatalf("plain linux vsphere run rejected: %v", err)
	}

	// AWS keeps supporting every feature the vSphere gate rejects.
	cfg.QAInfraProvider = "aws"
	cfg.InfraProvisioner.AirgapSetup = true
	t.Setenv("CREATE_EIP", "true")
	if err := validateProviderSupport(cfg); err != nil {
		t.Fatalf("aws run must not be gated: %v", err)
	}
}

func TestVsphereHostnamePrefix(t *testing.T) {
	got, err := vsphereHostnamePrefix("Smoke1", "rke2", "abcde")
	if err != nil || got != "dsf-smoke1-rke2-abcde" {
		t.Fatalf("got %q, %v; want lowercased dsf-smoke1-rke2-abcde", got, err)
	}

	// Longer than the AWS 24-char cap is fine: vSphere has no load balancer names to fit.
	if _, err = vsphereHostnamePrefix("a-much-longer-resource-name", "rke2", "abcde"); err != nil {
		t.Errorf("long prefix rejected: %v", err)
	}
	if _, err = vsphereHostnamePrefix("bad_name", "rke2", "abcde"); err == nil {
		t.Error("underscore in prefix accepted; the VM hostname would be invalid")
	}
}

func TestConfigureVsphereTFVarsWritesRunValuesAndEnvOverrides(t *testing.T) {
	cfg := vsphereConfig(t, "vsphere_template = \"old\" # base\nvsphere_network = \"net\"\n")
	t.Setenv("VSPHERE_TEMPLATE", "ubuntu-2404")
	t.Setenv("VSPHERE_NUM_CPUS", "6")
	t.Setenv("VSPHERE_DISK_SIZE_GB", "0")
	t.Setenv("VSPHERE_SERVER", "vc.example")
	t.Setenv("VSPHERE_USER", "svc")
	t.Setenv("VSPHERE_PASSWORD", "s3cret-sentinel")

	if err := configureVsphereTFVars(cfg); err != nil {
		t.Fatal(err)
	}

	got := readFile(t, cfg.InfraProvisioner.Terraform.TFVarsPath)
	for _, want := range []string{
		`vsphere_hostname_prefix = "dsf-smoke1-rke2-abcde"`,
		`ssh_user = "ubuntu"`,
		`public_ssh_key = "/tmp/id.pub"`,
		`private_ssh_key = "/keys/id"`,
		`run_id = "run-1"`,
		`arch = "arm64"`,
		`vsphere_template = "ubuntu-2404"`,
		"num_cpus = 6\n",
		"disk_size_gb = 0\n",
		`vsphere_network = "net"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("tfvars missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "vsphere_template") != 1 {
		t.Errorf("vsphere_template duplicated instead of replaced:\n%s", got)
	}
	for _, secret := range []string{"s3cret-sentinel", "vc.example", "VSPHERE_PASSWORD"} {
		if strings.Contains(got, secret) {
			t.Errorf("credential material %q leaked into tfvars", secret)
		}
	}
}

func TestThreadVsphereEnvRejectsBadNumbers(t *testing.T) {
	for _, tc := range []struct{ env, value string }{
		{"VSPHERE_NUM_CPUS", "0"},
		{"VSPHERE_NUM_CPUS", "four"},
		{"VSPHERE_MEMORY_MB", "-1"},
		{"VSPHERE_DISK_SIZE_GB", "-5"},
	} {
		cfg := vsphereConfig(t, "")
		t.Setenv(tc.env, tc.value)
		if err := threadVsphereEnvIntoTFVars(cfg.InfraProvisioner.Terraform.TFVarsPath); err == nil {
			t.Errorf("%s=%q accepted", tc.env, tc.value)
		}
	}
}

func TestVsphereTemplateRendersWithoutAWSReferences(t *testing.T) {
	cfg := vsphereConfig(t, "")
	cfg.InfraProvisioner.RootDir = repoRoot
	cfg.InfraProvisioner.QAInfraRepo = "github.com/rancher/qa-infra-automation"
	cfg.InfraProvisioner.QAInfraSHA = "0123456789012345678901234567890123456789"
	workDir := t.TempDir()
	cfg.InfraProvisioner.TFNodeSource = workDir
	cfg.InfraProvisioner.Terraform.MainTfPath = filepath.Join(workDir, "main.tf")

	src := rootTemplateDir(repoRoot, "vsphere")
	for _, f := range []string{"main.tf", "variables.tf"} {
		data, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(string(data)), "aws") {
			t.Errorf("vsphere %s references aws", f)
		}
		if f == "main.tf" {
			if err = os.WriteFile(cfg.InfraProvisioner.Terraform.MainTfPath, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	if err := updateMainTfModuleSource(cfg); err != nil {
		t.Fatal(err)
	}
	rendered := readFile(t, cfg.InfraProvisioner.Terraform.MainTfPath)
	want := "github.com/rancher/qa-infra-automation//tofu/vsphere/modules/cluster_nodes?ref=" + cfg.InfraProvisioner.QAInfraSHA
	if !strings.Contains(rendered, want) || strings.Contains(rendered, "placeholder-for-remote-module") {
		t.Errorf("module source not rewritten to %q:\n%s", want, rendered)
	}
}

func TestAWSTemplateStaysAtOriginalPath(t *testing.T) {
	for _, f := range []string{"main.tf", "variables.tf"} {
		if _, err := os.Stat(filepath.Join(rootTemplateDir(repoRoot, "aws"), f)); err != nil {
			t.Errorf("aws template %s missing from its original location: %v", f, err)
		}
	}
}

func TestValidateVsphereVMNameLen(t *testing.T) {
	vsphereConfig(t, "")
	t.Setenv("NO_OF_SERVER_NODES", "1")
	t.Setenv("NO_OF_WORKER_NODES", "12")

	// Longest tail is "etcd-cp-worker-0" (16), so a 46-char prefix fits exactly: 46+1+16 = 63.
	if err := validateVsphereVMNameLen(strings.Repeat("a", 46)); err != nil {
		t.Errorf("name of exactly 63 chars rejected: %v", err)
	}
	if err := validateVsphereVMNameLen(strings.Repeat("a", 47)); err == nil {
		t.Error("64-char VM name accepted; tofu apply would fail on it")
	}

	// Without env topology the worst-case role group is assumed.
	t.Setenv("NO_OF_SERVER_NODES", "")
	t.Setenv("NO_OF_WORKER_NODES", "")
	if err := validateVsphereVMNameLen(strings.Repeat("a", 46)); err == nil {
		t.Error("worst-case name over the limit accepted")
	}
}

func TestConfigureVsphereTFVarsRejectsOverlongResourceName(t *testing.T) {
	cfg := vsphereConfig(t, "")
	t.Setenv("NO_OF_SERVER_NODES", "")
	cfg.ResourceName = strings.Repeat("a", 60)
	if err := configureVsphereTFVars(cfg); err == nil {
		t.Fatal("overlong resource name accepted")
	}
}

func TestConfigureVsphereIgnoresAWSKeysInSharedTFVars(t *testing.T) {
	cfg := vsphereConfig(t, "aws_region = \"us-east-2\"\nvsphere_network = \"net\"\n")
	cfg.InfraProvisioner.TFNodeSource = filepath.Dir(cfg.InfraProvisioner.Terraform.TFVarsPath)
	t.Setenv("NO_OF_SERVER_NODES", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIA_SENTINEL")

	if err := configureVsphere(cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Cluster.Aws.Region != "" || cfg.Cluster.Aws.AccessKeyID != "" {
		t.Errorf("vsphere run picked up AWS settings (region=%q, key set=%t)",
			cfg.Cluster.Aws.Region, cfg.Cluster.Aws.AccessKeyID != "")
	}
}
