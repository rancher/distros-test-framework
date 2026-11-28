package qainfra

import (
	"context"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/rancher/distros-test-framework/internal/pkg/customflag"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"
)

type ProvisioningStep func(*driver.InfraConfig) error

var (
	qaCfg                  *driver.InfraConfig
	qaOnce                 sync.Once
	defaultContainerKeyDir = "/go/src/github.com/rancher/distros-test-framework"
)

func addQAInfraEnv(infraCfg *driver.InfraConfig) (*driver.InfraConfig, error) {
	var loadErr error
	qaOnce.Do(func() {
		qaCfg, loadErr = loadQAInfra(infraCfg)
	})
	if loadErr != nil {
		return nil, loadErr
	}
	if qaCfg == nil {
		return nil, errors.New("qainfra configuration was not initialized")
	}

	return qaCfg, nil
}

// loadQAInfra creates a configuration for qainfra driver. It fixes the run
// identity and the qa-infra commit before any cloud resource exists.
func loadQAInfra(i *driver.InfraConfig) (*driver.InfraConfig, error) {
	runID, err := resolveRunID(i.ResourceName)
	if err != nil {
		return nil, err
	}

	src, err := resolveQAInfraSource(context.Background())
	if err != nil {
		return nil, err
	}

	stateRoot := runStateRoot()
	envConfig := addEnvConfig(runDir(stateRoot, runID))

	ansiblePath, ansiblePathErr := getAnsiblePath(i.Product, isAirgap(i), networkEnv(i.Module))
	if ansiblePathErr != nil {
		return nil, fmt.Errorf("error getting ansible path: %w", ansiblePathErr)
	}

	sshConfig, err := setupSSHConfiguration(i, envConfig)
	if err != nil {
		return nil, fmt.Errorf("error setting up SSH configuration: %w", err)
	}

	infraConfig := buildInfraConfig(i, runID, src, envConfig, ansiblePath, sshConfig)

	// Later stages in this process (AfterSuite destroy) locate the run by these.
	if err := exportRunEnv(runID, stateRoot); err != nil {
		return nil, err
	}

	resources.LogLevel("info", "qainfra run id %s; state root %s", runID, stateRoot)

	return infraConfig, nil
}

func exportRunEnv(runID, stateRoot string) error {
	if err := os.Setenv(runIDEnv, runID); err != nil {
		return fmt.Errorf("export %s: %w", runIDEnv, err)
	}
	if err := os.Setenv(stateDirEnv, stateRoot); err != nil {
		return fmt.Errorf("export %s: %w", stateDirEnv, err)
	}

	return nil
}

// randomSuffix returns an n-character random suffix for tacking onto a resource name to avoid collisions in parallel.
func randomSuffix(n int) string {
	if n <= 0 {
		return ""
	}

	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n)
	}

	suffixAlphabet := "abcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]byte, n)
	for i, v := range b {
		out[i] = suffixAlphabet[int(v)%len(suffixAlphabet)]
	}

	return string(out)
}

// firstTFListItem extracts the first element of a tfvars list value
// (e.g. `["sg-xxx","sg-yyy"]` → `sg-xxx`). Returns the input unchanged if it
// isn't list-shaped.
func firstTFListItem(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "[") {
		return s
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	first, _, _ := strings.Cut(s, ",")

	return strings.Trim(strings.TrimSpace(first), `"`)
}

// addEnvConfig determines directory paths based on container/host environment.
// Tofu and Ansible working dirs live under the run dir so state outlives the container.
func addEnvConfig(runDirPath string) environmentConfig {
	defaultKeyDir := resources.BasePath()
	isContainer := resources.IsRunningInContainer()
	if isContainer {
		defaultKeyDir = defaultContainerKeyDir
	}

	return environmentConfig{
		defaultKeyDir: defaultKeyDir,
		runDir:        runDirPath,
		nodeSource:    filepath.Join(runDirPath, "tofu"),
		tempDir:       filepath.Join(runDirPath, "ansible"),
		isContainer:   isContainer,
	}
}

// getAnsiblePath returns the ansible path for the given product (the shared
// airgap playbook dir when airgap is requested, ansible/rke2/<env> for dualstack/ipv6).
func getAnsiblePath(product string, airgap bool, networkEnv string) (string, error) {
	if product == "" {
		return "", errors.New("product is required")
	}

	product = strings.ToLower(product)
	if product != "k3s" && product != "rke2" {
		return "", fmt.Errorf("unsupported product: %s", product)
	}
	if airgap {
		return airgapAnsiblePath, nil
	}
	if networkEnv != "" {
		return fmt.Sprintf("ansible/%s/%s", product, networkEnv), nil
	}

	return fmt.Sprintf("ansible/%s/default", product), nil
}

// setupSSHConfiguration prepares SSH configuration including key preparation.
func setupSSHConfiguration(i *driver.InfraConfig, envConfig environmentConfig) (driver.SSHConfig, error) {
	sshUser := i.Cluster.SSH.User
	sshPrivKeyPath := i.Cluster.SSH.PrivKeyPath

	// Adjust SSH key path for container environment.
	if envConfig.isContainer && sshPrivKeyPath != "" {
		sshPrivKeyPath = defaultContainerKeyDir + "/config/.ssh/aws_key.pem"
		resources.LogLevel("info", "Container detected: Using container SSH key path: %s", sshPrivKeyPath)
	}

	tmpSSHPubPath, err := prepareSSHKeys(sshPrivKeyPath, envConfig.runDir)
	if err != nil {
		return driver.SSHConfig{}, err
	}

	return driver.SSHConfig{
		PrivKeyPath: sshPrivKeyPath,
		User:        sshUser,
		PubKeyPath:  tmpSSHPubPath,
		KeyName:     i.Cluster.SSH.KeyName,
	}, nil
}

// clusterConfigFrom carries the cluster config forward into the qainfra.
func clusterConfigFrom(i *driver.InfraConfig) driver.Config {
	return driver.Config{
		Arch:        i.Cluster.Config.Arch,
		ServerFlags: i.Cluster.Config.ServerFlags,
		WorkerFlags: i.Cluster.Config.WorkerFlags,
		Product:     strings.ToLower(i.Product),
		Version:     i.InstallVersion,
		Channel:     i.Cluster.Config.Channel,
		// rpm/tar install method reaches the ansible playbook via addInstallMethod.
		InstallMethod: envOr("INSTALL_METHOD", "install_method"),
		InstallMode:   envOr("INSTALL_MODE", "install_mode"),

		DataStore:           i.Cluster.Config.DataStore,
		ExternalDb:          i.Cluster.Config.ExternalDb,
		ExternalDbEndpoint:  i.Cluster.Config.ExternalDbEndpoint,
		ExternalDbVersion:   i.Cluster.Config.ExternalDbVersion,
		ExternalDbGroupName: i.Cluster.Config.ExternalDbGroupName,
		ExternalDbNodeType:  i.Cluster.Config.ExternalDbNodeType,
	}
}

func buildInfraConfig(
	i *driver.InfraConfig,
	runID string,
	src qaInfraSource,
	envConfig environmentConfig,
	ansiblePath string,
	sshConfig driver.SSHConfig,
) *driver.InfraConfig {
	ansibleDir := filepath.Join(envConfig.tempDir, ansiblePath)

	return &driver.InfraConfig{
		ProvisionerModule: i.ProvisionerModule,
		ResourceName:      i.ResourceName,
		Product:           strings.ToLower(i.Product),
		Module:            i.Module,
		InstallVersion:    i.InstallVersion,
		QAInfraProvider:   i.QAInfraProvider,
		NodeOS:            i.NodeOS,
		CNI:               i.CNI,
		Cluster: &driver.Cluster{
			SSH:    sshConfig,
			Config: clusterConfigFrom(i),
			// Testcases read cluster.NodeOS directly (CIS/slemicro paths);
			// legacy fills it from tfvars, qainfra must thread it from env.
			NodeOS: i.NodeOS,
		},
		InfraProvisioner: &driver.InfraProvisionerConfig{
			Workspace:      runID,
			UniqueID:       uniqueIDFromRunID(runID),
			IsContainer:    envConfig.isContainer,
			RunID:          runID,
			RunDir:         envConfig.runDir,
			QAInfraRepo:    src.ModuleBase,
			QAInfraRef:     src.Ref,
			QAInfraSHA:     src.SHA,
			RootDir:        envConfig.defaultKeyDir,
			TFNodeSource:   envConfig.nodeSource,
			TempDir:        envConfig.tempDir,
			KubeconfigPath: filepath.Join(ansibleDir, "kubeconfig.yaml"),
			Inventory: driver.Inventory{
				Path: filepath.Join(ansibleDir, "inventory.yml"),
			},
			Ansible: driver.Ansible{
				Dir:  ansibleDir,
				Path: ansiblePath,
			},
			Terraform: driver.Terraform{
				TFVarsPath: filepath.Join(envConfig.nodeSource, "vars.tfvars"),
				MainTfPath: filepath.Join(envConfig.nodeSource, "main.tf"),
			},
			OpenTofuOutputs: driver.OpenTofuOutputs{},
			AirgapSetup:     isAirgap(i),
			ProxySetup:      false,
		},
	}
}

// environmentConfig holds environment-specific configuration.
type environmentConfig struct {
	defaultKeyDir string
	runDir        string
	nodeSource    string
	tempDir       string
	isContainer   bool
}

func loadQAInfraTFVars(clusterConfig *driver.Cluster, airgapSetup, proxySetup bool, nodeSource string) error {
	varsFile := filepath.Join(nodeSource, "vars.tfvars")

	if err := loadVarsFromFile(
		clusterConfig,
		airgapSetup,
		proxySetup,
		varsFile,
	); err != nil {
		return fmt.Errorf("failed to load qainfra vars: %w", err)
	}

	clusterConfig.Aws.AccessKeyID = os.Getenv("AWS_ACCESS_KEY_ID")
	clusterConfig.Aws.SecretAccessKey = os.Getenv("AWS_SECRET_ACCESS_KEY")

	resources.LogLevel("debug", "Cluster configuration loaded from vars.tfvars")

	return nil
}

// loadVarsFromFile loads variables from a vars.tfvars file into cluster config.
//
//nolint:staticcheck // TODO: remove this nolint once we have implemented airgap and proxy support.
func loadVarsFromFile(clusterConfig *driver.Cluster, airgapSetup, proxySetup bool, filename string) error {
	content, err := os.ReadFile(filename)
	if err != nil {
		return fmt.Errorf("failed to read vars file: %w", err)
	}

	lines := strings.Split(string(content), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		if parts := strings.SplitN(line, "=", 2); len(parts) == 2 {
			key := strings.TrimSpace(parts[0])
			value := tfvarsValue(parts[1])

			switch key {
			case "aws_region":
				clusterConfig.Aws.Region = value
			case "aws_subnet", "subnets":
				clusterConfig.Aws.Subnets = value
			case "availability_zone":
				clusterConfig.Aws.AvailabilityZone = value
			case "sg_id", "aws_security_group":
				// qainfra writes `aws_security_group = ["sg-xxx"]` (a list).
				// CreateInstances takes a single SG, so use the first element.
				clusterConfig.Aws.SgId = firstTFListItem(value)
			case "vpc_id", "aws_vpc":
				clusterConfig.Aws.VPCID = value
			case "public_ssh_key":
				// this value came from runtime not from the vars.tfvars file.
			case "aws_ssh_user":
				clusterConfig.SSH.User = value
			case "aws_ami":
				clusterConfig.Aws.EC2.Ami = value
			case "volume_size":
				clusterConfig.Aws.EC2.VolumeSize = value
			case "ec2_instance_class", "instance_type":
				clusterConfig.Aws.EC2.InstanceClass = value
			case "aws_volume_type":
				clusterConfig.Aws.EC2.VolumeType = value
			case "aws_volume_size":
				clusterConfig.Aws.EC2.VolumeSize = value
			case "airgap_setup":
				//nolint:ineffassign // TODO: implement airgap support
				airgapSetup = false
			case "proxy_setup":
				//nolint:ineffassign // TODO: implement proxy support
				proxySetup = false
			}
		}
	}

	return nil
}

func setupDirectories(config *driver.InfraConfig) error {
	// 0755: the Jenkins agent (any uid) reads run.json/destroy.sh; secrets stay 0600.
	if err := os.MkdirAll(config.InfraProvisioner.RunDir, 0o755); err != nil {
		return fmt.Errorf("failed to create run directory %s: %w", config.InfraProvisioner.RunDir, err)
	}
	directories := []string{
		config.InfraProvisioner.TFNodeSource,
		config.InfraProvisioner.TempDir,
	}

	for _, dir := range directories {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}

	return nil
}

// writeRunManifest records the run before any cloud resource exists so an
// independent process can always find and destroy exactly this run.
func writeRunManifest(config *driver.InfraConfig) error {
	ip := config.InfraProvisioner
	m := &runManifest{
		RunID:         ip.RunID,
		Workspace:     ip.Workspace,
		Product:       config.Product,
		Module:        config.Module,
		ResourceName:  config.ResourceName,
		QAInfraRepo:   ip.QAInfraRepo,
		QAInfraRef:    ip.QAInfraRef,
		QAInfraSHA:    ip.QAInfraSHA,
		TofuDir:       ip.TFNodeSource,
		AnsibleDir:    ip.TempDir,
		DestroyPolicy: bool(customflag.ServiceFlag.Destroy),
		Status:        runStatusCreated,
	}
	if err := writeManifest(ip.RunDir, m); err != nil {
		return err
	}
	logRunHandoff(ip.RunDir, m)

	return nil
}

// buildClusterConfig todo: adjust to add missing data for all tests run.
func buildClusterConfig(config *driver.InfraConfig) error {
	if config.Cluster.Config.DataStore == "" {
		config.Cluster.Config.DataStore = "etcd"
	}

	applyExternalDatastore(config)

	nodes, data, err := extractNodesFromTofuOutput(config)
	if err != nil {
		return fmt.Errorf("failed to extract nodes from tofu output: %w", err)
	}

	airgap := config.InfraProvisioner.AirgapSetup
	ipv6Only := networkEnv(config.Module) == envIPv6
	var serverIPs, agentIPs, winAgentIPs []string
	for _, node := range nodes {
		addr := node.address(airgap, ipv6Only)
		switch {
		case addr == "":
			return fmt.Errorf("node %s has no usable address (airgap=%t ipv6only=%t)", node.name, airgap, ipv6Only)
		case node.os == "windows":
			winAgentIPs = append(winAgentIPs, addr)
		case isServerRole(node.role):
			serverIPs = append(serverIPs, addr)
		default:
			agentIPs = append(agentIPs, addr)
		}
	}

	config.Cluster.ServerIPs = serverIPs
	config.Cluster.AgentIPs = agentIPs
	config.Cluster.WinAgentIPs = winAgentIPs
	config.Cluster.NumServers = len(serverIPs)
	config.Cluster.NumAgents = len(agentIPs)
	config.Cluster.NumWinAgents = len(winAgentIPs)
	config.Cluster.Status = "cluster created"

	if err := applyBastion(config, data); err != nil {
		return err
	}

	applySplitRolesIfEnabled(config, nodes)

	resources.LogLevel("info", "Built cluster config: %d servers, %d agents, %d windows agents",
		len(serverIPs), len(agentIPs), len(winAgentIPs))
	resources.LogLevel("debug", "Server IPs: %v", serverIPs)
	resources.LogLevel("debug", "Agent IPs: %v", agentIPs)
	resources.LogLevel("debug", "Windows Agent IPs: %v", winAgentIPs)

	return nil
}

// applyExternalDatastore injects `datastore-endpoint` into server flags for external datastore (kine); no-op otherwise.
func applyExternalDatastore(config *driver.InfraConfig) {
	cfg := &config.Cluster.Config
	if !strings.EqualFold(cfg.DataStore, "external") {
		return
	}

	// no initial env endpoint → read the one the external_db Tofu module just rendered.(our normal usage)
	if cfg.ExternalDbEndpoint == "" {
		if ep := fetchDatastoreEndpoint(config.InfraProvisioner.TFNodeSource); ep != "" {
			cfg.ExternalDbEndpoint = ep
			resources.LogLevel("info", "Resolved datastore-endpoint from external_db Tofu module")
		}
	}

	if cfg.ExternalDbEndpoint == "" {
		resources.LogLevel("warn",
			"DataStore is external but no endpoint is available — set EXTERNAL_DB_ENDPOINT, or "+
				"provide EXTERNAL_DB/DB_* so the external_db Tofu module provisions one. "+
				"Falling back to embedded etcd.")

		return
	}

	if strings.Contains(strings.ToLower(cfg.ServerFlags), "datastore-endpoint") {
		resources.LogLevel("debug", "datastore-endpoint already present in server flags; leaving as-is")

		return
	}

	endpointFlag := "datastore-endpoint: " + cfg.ExternalDbEndpoint
	if strings.TrimSpace(cfg.ServerFlags) == "" {
		cfg.ServerFlags = endpointFlag
	} else {
		cfg.ServerFlags = cfg.ServerFlags + `\n` + endpointFlag
	}

	dbKind := cfg.ExternalDb
	if dbKind == "" {
		dbKind = "external"
	}
	resources.LogLevel("info", "Using external datastore (%s); injected datastore-endpoint into server flags", dbKind)
}

// applyBastion records the bastion from cluster_nodes_json; airgap, dualstack and ipv6 require one.
func applyBastion(config *driver.InfraConfig, data *clusterNodesJSON) error {
	if data.Bastion == nil {
		if config.InfraProvisioner.AirgapSetup {
			return errors.New("airgap run but cluster_nodes_json has no bastion: " +
				"the qa-infra ref lacks bastion support (schema v2)")
		}
		if env := networkEnv(config.Module); env != "" {
			return fmt.Errorf("%s run but cluster_nodes_json has no bastion_ip: "+
				"the qa-infra ref lacks the %s module bastion", env, env)
		}

		return nil
	}
	config.Cluster.Bastion = driver.BastionConfig{
		PublicIPv4Addr: data.Bastion.PublicIP,
		PublicDNS:      data.Bastion.PublicDNS,
		PrivateIP:      data.Bastion.PrivateIP,
	}
	config.Cluster.NumBastion = 1
	resources.LogLevel("info", "Bastion: %s (%s)", data.Bastion.PublicIP, data.Bastion.PublicDNS)
	if networkEnv(config.Module) != "" {
		// IPv6 node addresses may be unroutable from the runner; post-provision SSH jumps via the bastion.
		resources.SetSSHBastion(data.Bastion.PublicIP)
	}

	return nil
}

func isServerRole(role string) bool {
	return strings.Contains(role, "etcd") || strings.Contains(role, "cp")
}

const runPublicKeyName = "key.pub"

// prepareSSHKeys derives the public key into the persisted run directory because
// tofu re-evaluates file(public_ssh_key) during fallback cleanup in a fresh container.
func prepareSSHKeys(envKeyPath, keyDir string) (pubPath string, err error) {
	tmpPvtKeyPath := "/tmp/aws_key.pem"
	pubPath = "/tmp/" + runPublicKeyName
	if keyDir != "" {
		if mkErr := os.MkdirAll(keyDir, 0o755); mkErr != nil {
			return "", fmt.Errorf("create key dir %s: %w", keyDir, mkErr)
		}
		pubPath = filepath.Join(keyDir, runPublicKeyName)
	}

	if copyErr := resources.CopyFileContents(envKeyPath, tmpPvtKeyPath, 0o600); copyErr != nil {
		return "", fmt.Errorf("copy private key: %w", copyErr)
	}

	pubLine, err := authorizedKeyFromPrivateFile(tmpPvtKeyPath)
	if err != nil {
		return "", fmt.Errorf("derive public key: %w", err)
	}

	if writeErr := os.WriteFile(pubPath, []byte(pubLine+"\n"), 0o644); writeErr != nil {
		return "", fmt.Errorf("write pub file: %w", writeErr)
	}

	return pubPath, nil
}

// authorizedKeyFromPrivateFile parses RSA/ED25519/ECDSA PEM (unencrypted).
func authorizedKeyFromPrivateFile(privateKeyPath string) (string, error) {
	key, err := os.ReadFile(privateKeyPath)
	if err != nil {
		return "", fmt.Errorf("read private key %s: %w", privateKeyPath, err)
	}

	block, _ := pem.Decode(key)
	if block == nil {
		return "", fmt.Errorf("no PEM block found in %s", privateKeyPath)
	}

	signer, signErr := ssh.ParsePrivateKey(key)
	if signErr != nil {
		return "", fmt.Errorf("parse private key %s: %w", privateKeyPath, signErr)
	}

	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))), nil
}

// runCmdWithTimeout executes a command with a specific timeout.
func runCmdWithTimeout(dir string, timeout time.Duration, name string, args ...string) error {
	timeoutCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(timeoutCtx, name, args...)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	// tofu/ansible fork providers and ssh: on timeout the whole group must die, not just the parent.
	killProcessGroupOnCancel(cmd)

	resources.LogLevel("info", "Running with %v timeout: %s %v (in %s)", timeout, name, args, dir)
	err := cmd.Run()

	if errors.Is(timeoutCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("command timed out after %v: %s %v", timeout, name, args)
	}

	return err
}

// tfvarsValue extracts a tfvars scalar, dropping inline comments — a naive
// quote-trim kept trailing `" # RHEL 9.8"` and fed malformed AMI ids to EC2.
func tfvarsValue(raw string) string {
	raw = strings.TrimSpace(raw)
	if start := strings.Index(raw, `"`); start != -1 {
		if end := strings.Index(raw[start+1:], `"`); end != -1 {
			return raw[start+1 : start+1+end]
		}
	}
	if hash := strings.Index(raw, "#"); hash != -1 {
		raw = strings.TrimSpace(raw[:hash])
	}

	return raw
}
