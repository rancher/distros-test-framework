package testcase

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/aws"
	"github.com/rancher/distros-test-framework/internal/pkg/rancher"
	"github.com/rancher/distros-test-framework/internal/pkg/ui"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	day1CustomCluster = "day1-custom"
	day1ImportCluster = "day1-import"
	day1Marker        = "dtf-day1-marker"
	provisionSelect   = `[data-testid="clusterBasics__kubernetesVersions"]`
	importedSelect    = `[data-testid="cruimported-kubernetesversion"]`
	cniSelect         = `[data-testid="cluster-rke2-cni-select"]`
	clusterListPath   = "/dashboard/c/_/manager/provisioning.cattle.io.cluster"
)

// RancherDay1Config is the validated input of the day-1 flow.
type RancherDay1Config struct {
	Product         string
	Version         string // under test: custom cluster version and imported upgrade target
	PreviousVersion string // released version the imported cluster starts on
	DataURL         string
	KDMSource       string // the KDM_SOURCE input: a PR or data.json URL
	KDMBranch       string // the KDM PR's base branch, already checked against the Rancher line; "" for a URL
	ResourceName    string
	ProvisionNodes  [][]string // roles per custom cluster node, from rancher.ParseLayout
	ImportNodes     [][]string // roles per imported cluster node; servers first
	// RunProvision and RunImport select the provision and import+upgrade workflows; RunSnapshot adds the
	// etcd snapshot/restore of the provisioned cluster.
	RunProvision, RunImport, RunSnapshot bool
	// RunReboot selects the host cluster reboot check.
	RunReboot    bool
	ProvisionCNI string // rke2 cni the custom cluster must run, resolved against KDM
	ImportCNI    string // rke2 cni the standalone cluster must run, resolved against KDM
	// ImportServerFlags and ImportWorkerFlags are extra config.yaml settings for the rke2 standalone nodes.
	ImportServerFlags, ImportWorkerFlags map[string]any
	ImportOptionalFiles                  []rancher.OptionalFile // fetched on standalone servers before rke2 starts
	// ForcePasswordChange makes Rancher ask for a new admin password at the next UI login after the run.
	ForcePasswordChange bool
}

// RancherDay1 carries state between the ordered Rancher day-1 specs.
type RancherDay1 struct {
	RancherDay1Config
	cluster      *driver.Cluster
	artifactsDir string
	baseURL      string

	api           *rancher.Client
	browser       *ui.Browser
	awsClient     *aws.Client
	adminUser     string
	adminPassword string

	customID, customKubectlIP string
	importID, importKubectlIP string
	nodeIPs                   map[string]string // node name -> public IP, for debug collection
	customReady               bool
	snapshot, snapshotFile    string
	debugRuns                 int
}

// NewRancherDay1 prepares the day-1 flow; versions must already be validated against data.json.
func NewRancherDay1(cluster *driver.Cluster, cfg *RancherDay1Config) *RancherDay1 {
	return &RancherDay1{
		RancherDay1Config: *cfg,
		cluster:           cluster,
		artifactsDir:      filepath.Join(resources.BasePath(), "artifacts", "rancherday1"),
		baseURL:           "https://" + cluster.FQDN,
		nodeIPs:           map[string]string{},
	}
}

// ConnectRancher completes first-login setup, logs in through the API and opens an authenticated browser.
func (r *RancherDay1) ConnectRancher() {
	encoded, err := rancherKubectl("get", "secret", "-n", "cattle-system", "bootstrap-secret",
		"-o", "jsonpath={.data.bootstrapPassword}")
	Expect(err).NotTo(HaveOccurred(), "read rancher bootstrap-secret")
	password, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	Expect(err).NotTo(HaveOccurred(), "decode rancher bootstrap password")
	r.adminPassword = string(password)
	r.writeAccessFile()

	// The dashboard sends a fresh admin to the setup wizard unless first login is already complete.
	setRancherSetting("first-login", "false")
	setRancherSetting("eula-agreed", time.Now().UTC().Format(time.RFC3339))
	serverURL, _ := rancherKubectl("get", "settings.management.cattle.io", "server-url", "-o", "jsonpath={.value}")
	if serverURL == "" {
		setRancherSetting("server-url", r.baseURL)
	}
	r.adminUser, err = rancherKubectl("get", "users.management.cattle.io",
		"-o", `jsonpath={range .items[?(@.username=="admin")]}{.metadata.name}{end}`)
	Expect(err).NotTo(HaveOccurred(), "find rancher admin user")
	Expect(r.adminUser).NotTo(BeEmpty(), "rancher admin user not found")
	Expect(setMustChangePassword(r.adminUser, false)).To(Succeed(), "clear admin mustChangePassword for the test session")
	resources.LogLevel("info", "Cleared mustChangePassword on rancher admin user %s for the test session", r.adminUser)
	v, verr := rancherKubectl("get", "settings.management.cattle.io", "server-version", "-o", "jsonpath={.value}")
	if verr == nil {
		resources.LogLevel("info", "Rancher server-version %s at %s", v, r.baseURL)
	}

	caPEM, err := rancherKubectl("get", "settings.management.cattle.io", "cacerts", "-o", "jsonpath={.value}")
	Expect(err).NotTo(HaveOccurred(), "read rancher cacerts setting")
	r.api, err = rancher.NewClient(r.baseURL, caPEM)
	Expect(err).NotTo(HaveOccurred())

	Eventually(func() error {
		return r.api.Login(context.Background(), "admin", string(password))
	}, "5m", "15s").Should(Succeed(), "log in to rancher API at %s", r.baseURL)
	waitRancherWebhook()

	spki := ""
	if caPEM != "" {
		spki, err = rancher.LeafSPKI(context.Background(), r.baseURL, caPEM)
		Expect(err).NotTo(HaveOccurred())
	}
	r.browser, err = ui.New(ui.Options{
		BaseURL:      r.baseURL,
		SessionToken: r.api.Token(),
		TrustedSPKI:  spki,
		ArtifactsDir: filepath.Join(r.artifactsDir, "screenshots"),
	})
	Expect(err).NotTo(HaveOccurred(), "start headless browser")
	r.browser.AddSecrets(string(password))

	r.openAndShoot(clusterListPath, "local", "rancher-logged-in")
}

// RebootHost reboots every host cluster node at once and checks Rancher comes back: the nodes
// boot again, become Ready, Rancher and its webhook roll out and the API answers.
func (r *RancherDay1) RebootHost() {
	if !r.RunReboot {
		Skip("host reboot not selected (runReboot=false)")
	}
	r.requireAPI()
	// Rancher never retries a chart a reboot leaves pending-*, so reboot only after its charts are idle.
	waitRancherIdle("before the host reboot", rebootQuiet, "30m")
	downstream := r.readyDownstream("before the host reboot")
	ips := append(append([]string{}, r.cluster.ServerIPs...), r.cluster.AgentIPs...)
	boots := make(map[string]string, len(ips))
	for _, ip := range ips {
		id, err := onNode(ip, bootIDCmd, time.Minute)
		Expect(err).NotTo(HaveOccurred(), "read boot id of host node %s", ip)
		boots[ip] = strings.TrimSpace(id)
	}
	for _, ip := range ips {
		out, err := onNode(ip, rebootCmd, time.Minute)
		logCommand("Reboot host node "+ip, rebootCmd, out, err)
		Expect(err).NotTo(HaveOccurred(), "schedule reboot of host node %s", ip)
	}
	for _, ip := range ips {
		// A new boot id proves the node really rebooted, not that SSH answered before the reboot fired.
		Eventually(func() error {
			id, err := onNode(ip, bootIDCmd, 30*time.Second)
			if err != nil {
				return err
			}
			if strings.TrimSpace(id) == boots[ip] {
				return errors.New("still on the boot before the reboot")
			}

			return nil
		}, "15m", "15s").Should(Succeed(), "host node %s did not come back from the reboot", ip)
		resources.LogLevel("info", "Host node %s rebooted", ip)
	}

	var last string
	Eventually(func(g Gomega) {
		out, err := rancherKubectl("get", "nodes", "-o", "jsonpath={range .items[*]}{.metadata.name}="+
			"{.status.nodeInfo.kubeletVersion}={.status.conditions[?(@.type==\"Ready\")].status} {end}")
		g.Expect(err).NotTo(HaveOccurred())
		logChange(&last, "Waiting for the host nodes after the reboot", out)
		g.Expect(checkNodes(out, r.Version, len(ips))).To(Succeed())
	}, "15m", "20s").Should(Succeed(), "host nodes not Ready after the reboot")
	waitDeployment("rancher", "15m")
	waitRancherWebhook()
	waitCattleDeployments("15m")
	waitRancherIdle("after the host reboot", 0, "15m")
	waitDownstreamReady(downstream, "after the host reboot")
	Eventually(func() error {
		_, err := r.api.ChannelReleases(context.Background(), r.Product)
		return err
	}, "10m", "15s").Should(Succeed(), "rancher API not answering after the host reboot")
	r.openAndShoot(clusterListPath, "local", "rancher-after-host-reboot")
}

// rebootCmd delays the reboot so the SSH command returns cleanly instead of dying with the connection.
const rebootCmd = "sudo systemd-run --on-active=5 systemctl reboot"

// LoadKDM points Rancher at the data.json under test and waits until its channel server offers the version.
func (r *RancherDay1) LoadKDM() {
	r.requireAPI()

	raw, err := rancherKubectl("get", "settings.management.cattle.io", "rke-metadata-config", "-o", "jsonpath={.value}")
	Expect(err).NotTo(HaveOccurred(), "read rke-metadata-config")
	cfg := map[string]string{"refresh-interval-minutes": "1440"}
	if strings.TrimSpace(raw) != "" {
		Expect(json.Unmarshal([]byte(raw), &cfg)).To(Succeed(), "decode rke-metadata-config %q", raw)
	}
	resources.LogLevel("info", "Replacing KDM url %q with %q", cfg["url"], r.DataURL)
	cfg["url"] = r.DataURL
	value, err := json.Marshal(cfg)
	Expect(err).NotTo(HaveOccurred())
	// Rancher refreshes its channel server as soon as this setting changes.
	setRancherSetting("rke-metadata-config", string(value))

	var offered []string
	Eventually(func(g Gomega) {
		offered, err = r.api.ChannelReleases(context.Background(), r.Product)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(offered).To(ContainElement(r.Version))
	}, "10m", "15s").Should(Succeed(),
		"rancher never offered %s from %s; check minChannelServerVersion/maxChannelServerVersion",
		r.Version, r.DataURL)
	resources.LogLevel("info", "Rancher offers %s versions: %v", r.Product, offered)
}

// CheckKDMSource records that the KDM PR targets this Rancher line's branch and lists both versions;
// both were checked before any infrastructure was created.
func (r *RancherDay1) CheckKDMSource() {
	if r.KDMBranch == "" {
		Skip("KDM_SOURCE is a data.json URL, not a PR, so there is no target branch to check")
	}
	resources.LogLevel("info", "KDM PR %s targets %s, the branch this Rancher line reads; its data.json %s lists %s and %s",
		r.KDMSource, r.KDMBranch, r.DataURL, r.Version, r.PreviousVersion)
}

// CheckCreateDropdown screenshots the create-cluster version dropdown and checks the version under test is listed;
// on rke2 it does the same for the Container Network dropdown and the provision CNI.
func (r *RancherDay1) CheckCreateDropdown() {
	r.requireProvisionRun()
	createPath := clusterListPath + "/create?type=custom#basic"
	r.checkDropdown(createPath, provisionSelect, "create", r.Version)
	if r.Product == "rke2" {
		r.checkDropdown(createPath, cniSelect, "create-cni", r.ProvisionCNI)
	}
}

// ProvisionCustom creates a custom cluster on the version under test and registers the ProvisionNodes layout.
func (r *RancherDay1) ProvisionCustom() {
	r.requireProvisionRun()
	resources.LogLevel("debug", "Provision cluster cni %q", r.ProvisionCNI)
	id := createRancherCluster(day1CustomCluster, r.Version, r.ProvisionCNI)
	token := r.registrationToken(id, "node command",
		func(t *rancher.RegistrationToken) string { return t.InsecureNodeCommand })

	names := make([]string, len(r.ProvisionNodes))
	for i, roles := range r.ProvisionNodes {
		names[i] = fmt.Sprintf("day1-custom-%d-%s", i+1, strings.Join(roles, "-"))
	}
	ips, privateIPs := r.createNodes(names...)
	for i, roles := range r.ProvisionNodes {
		resources.LogLevel("info", "Custom %s node %s (%s): public IP %s, private IP %s",
			day1CustomCluster, names[i], strings.Join(roles, "+"), ips[i], privateIPs[i])
		register := token.InsecureNodeCommand + " --" + strings.Join(roles, " --")
		out, err := onNodeStdin(ips[i], register, registerTimeout)
		logCommand("Register "+names[i]+" on "+ips[i], token.Redact(register), token.Redact(out), redactErr(token, err))
		Expect(err).NotTo(HaveOccurred(), "register %v node %s to %s; installer output so far:\n%s",
			roles, ips[i], day1CustomCluster, tailLines(token.Redact(strings.TrimSpace(out)), 15))
		// etcd-only and worker-only nodes run no apiserver, so check the cluster from a control-plane node.
		if r.customKubectlIP == "" && rancher.CountRole([][]string{roles}, "controlplane") == 1 {
			r.customKubectlIP = ips[i]
		}
	}

	r.waitClusterVersion(day1CustomCluster, id, r.customKubectlIP, r.Version, len(r.ProvisionNodes), "40m")
	r.customID, r.customReady = id, true
	r.logNodeConfigs("day1-custom-")
	r.checkCNI(day1CustomCluster, r.customKubectlIP, r.ProvisionCNI)
	r.openAndShoot(clusterListPath, day1CustomCluster, "custom-provisioned-"+r.Version)
}

// SnapshotCustom writes a marker ConfigMap and takes an on-demand etcd snapshot that contains it.
func (r *RancherDay1) SnapshotCustom() {
	r.requireSnapshotRun()
	kubectl := downstreamKubectl(r.Product)
	markerCmd := kubectl + " delete configmap " + day1Marker + " -n default --ignore-not-found && " +
		kubectl + " create configmap " + day1Marker + " -n default --from-literal=phase=before-snapshot"
	out, err := onNode(r.customKubectlIP, markerCmd, time.Minute)
	logCommand("Create marker on "+day1CustomCluster+" via "+r.customKubectlIP, markerCmd, out, err)
	Expect(err).NotTo(HaveOccurred(), "create marker configmap")

	before, err := rancher.SnapshotNames(listSnapshots())
	Expect(err).NotTo(HaveOccurred())
	gen := bumpGeneration("etcdSnapshotCreate", `{"generation":%d}`)
	r.waitControlPlane("etcd snapshot create", "20m",
		func(cp *rancher.ControlPlane) bool { return cp.SnapshotCreated(gen) },
		func(cp *rancher.ControlPlane) bool { return cp.SnapshotCreateFailed(gen) })

	Eventually(func() error {
		r.snapshot, r.snapshotFile, err = rancher.NewSnapshot(listSnapshots(), before)
		return err
	}, "5m", "15s").Should(Succeed(), "snapshot object for generation %d", gen)
	resources.LogLevel("info", "Created etcd snapshot %s (%s)", r.snapshot, r.snapshotFile)

	r.openAndShoot(clusterListPath+"/"+rancher.FleetNamespace+"/"+day1CustomCluster+"#snapshots",
		r.snapshotFile, "custom-snapshot")
}

// RestoreCustom deletes the marker, restores the snapshot and checks the marker is back.
func (r *RancherDay1) RestoreCustom() {
	r.requireSnapshotRun()
	if r.snapshot == "" {
		Skip("no etcd snapshot was taken")
	}
	kubectl := downstreamKubectl(r.Product)
	deleteCmd := kubectl + " delete configmap " + day1Marker + " -n default"
	out, err := onNode(r.customKubectlIP, deleteCmd, time.Minute)
	logCommand("Delete marker on "+day1CustomCluster+" before restore", deleteCmd, out, err)
	Expect(err).NotTo(HaveOccurred(), "delete marker configmap before restore")

	restore := fmt.Sprintf(`{"name":%q,"generation":%%d,"restoreRKEConfig":"none"}`, r.snapshot)
	gen := bumpGeneration("etcdSnapshotRestore", restore)
	r.waitControlPlane("etcd snapshot restore", "40m",
		func(cp *rancher.ControlPlane) bool { return cp.SnapshotRestored(gen) },
		func(cp *rancher.ControlPlane) bool { return cp.SnapshotRestoreFailed(gen) })

	getCmd := kubectl + " get configmap " + day1Marker + " -n default -o jsonpath={.data.phase}"
	Eventually(func() error {
		out, err = onNode(r.customKubectlIP, getCmd, time.Minute)
		return err
	}, "10m", "15s").Should(Succeed(), "marker configmap missing after restoring %s", r.snapshot)
	logCommand("Marker after restoring "+r.snapshot, getCmd, out, nil)
	r.waitClusterVersion(day1CustomCluster, r.customID, r.customKubectlIP, r.Version, len(r.ProvisionNodes), "20m")
	r.openAndShoot(clusterListPath, day1CustomCluster, "custom-restored")
}

// ImportStandalone installs the previous release on the ImportNodes layout and imports it into Rancher.
func (r *RancherDay1) ImportStandalone() {
	r.requireImportRun()
	names, kinds := make([]string, len(r.ImportNodes)), make([]string, len(r.ImportNodes))
	for i, roles := range r.ImportNodes {
		kinds[i] = "agent"
		if rancher.IsServer(roles) {
			kinds[i] = "server"
		}
		names[i] = fmt.Sprintf("day1-import-%d-%s", i+1, kinds[i])
	}
	ips, privateIPs := r.createNodes(names...)
	var servers, agents []string
	for i := range names {
		resources.LogLevel("info", "Standalone %s %s node %s: public IP %s, private IP %s",
			r.Product, kinds[i], names[i], ips[i], privateIPs[i])
		if kinds[i] == "server" {
			servers = append(servers, ips[i]+" ("+privateIPs[i]+")")
		} else {
			agents = append(agents, ips[i]+" ("+privateIPs[i]+")")
		}
	}
	r.importKubectlIP = ips[0]
	r.installStandalone(ips, privateIPs[0])
	resources.LogLevel("info", "Standalone %s %s cluster installed; servers: %s; agents: %s",
		r.Product, r.PreviousVersion, strings.Join(servers, ", "), orNone(agents))
	r.logNodeConfigs("day1-import-")

	id := createRancherCluster(day1ImportCluster, "", "")
	token := r.registrationToken(id, "import command",
		func(t *rancher.RegistrationToken) string { return t.InsecureCommand })
	cmd, err := rancher.ImportCommand(token.InsecureCommand, downstreamKubectl(r.Product))
	Expect(err).NotTo(HaveOccurred())
	// The token in the manifest URL registers clusters to this Rancher, so it is masked in the log.
	resources.LogLevel("info", "Importing %s into Rancher from node %s with: %s",
		day1ImportCluster, r.importKubectlIP, token.Redact(cmd))
	attempt := 0
	Eventually(func() error {
		attempt++
		out, runErr := onNodeStdin(r.importKubectlIP, cmd, 3*time.Minute)
		if runErr != nil {
			resources.LogLevel("warn", "Import attempt %d on %s failed: %s\n%s", attempt, r.importKubectlIP,
				token.Redact(runErr.Error()), token.Redact(out))

			return errors.New(token.Redact(runErr.Error()))
		}
		resources.LogLevel("info", "Import attempt %d on %s output:\n%s", attempt, r.importKubectlIP,
			token.Redact(strings.TrimSpace(out)))

		return nil
	}, "10m", "20s").Should(Succeed(), "apply rancher import manifest on %s", r.importKubectlIP)

	r.waitClusterVersion(day1ImportCluster, id, r.importKubectlIP, r.PreviousVersion, len(r.ImportNodes), "20m")
	r.importID = id
	r.checkCNI(day1ImportCluster, r.importKubectlIP, r.ImportCNI)
	r.openAndShoot(clusterListPath, day1ImportCluster, "imported-"+r.PreviousVersion)
}

// installStandalone starts the first server with cluster-init, then joins the other servers one at a time and the agents.
func (r *RancherDay1) installStandalone(ips []string, firstPrivateIP string) {
	first := map[string]any{}
	if r.Product == "k3s" {
		// rke2 always runs embedded etcd; k3s needs cluster-init for servers to join.
		first["cluster-init"] = true
	}
	r.prepareStandaloneNode(ips[0], "server", first)
	install := standaloneInstallCmd(r.Product, r.PreviousVersion, "server")
	out, err := onNode(ips[0], install, 15*time.Minute)
	logCommand("Install first "+r.Product+" server on "+ips[0], install, out, err)
	Expect(err).NotTo(HaveOccurred(), "install %s %s server on %s", r.Product, r.PreviousVersion, ips[0])

	var joinToken string
	Eventually(func() (err error) {
		joinToken, err = onNode(ips[0], "sudo cat /var/lib/rancher/"+r.Product+"/server/node-token", time.Minute)
		return err
	}, "5m", "10s").Should(Succeed(), "read join token from %s", ips[0])
	r.browser.AddSecrets(joinToken)

	port := "6443"
	if r.Product == "rke2" {
		port = "9345"
	}
	joinURL := "https://" + net.JoinHostPort(firstPrivateIP, port)
	for i := 1; i < len(ips); i++ {
		kind := "agent"
		if rancher.IsServer(r.ImportNodes[i]) {
			kind = "server"
		}
		r.prepareStandaloneNode(ips[i], kind, map[string]any{"server": joinURL, "token": joinToken})
		install = standaloneInstallCmd(r.Product, r.PreviousVersion, kind)
		out, err = onNode(ips[i], install, 15*time.Minute)
		logCommand("Join "+r.Product+" "+kind+" "+ips[i]+" to "+joinURL, install, out, err)
		Expect(err).NotTo(HaveOccurred(), "join %s %s on %s", kind, r.PreviousVersion, ips[i])
	}
}

// prepareStandaloneNode prepares the host for the node's flags and writes its config.yaml;
// owned holds the settings the test controls, which the flags may not override.
func (r *RancherDay1) prepareStandaloneNode(ip, kind string, owned map[string]any) {
	flags := r.ImportWorkerFlags
	if kind == "server" {
		flags = r.ImportServerFlags
		if r.ImportCNI != "" && rancher.FlagsCNI(flags) == "" {
			owned["cni"] = r.ImportCNI
		}
		for i := range r.ImportOptionalFiles {
			fetchOptionalFile(ip, &r.ImportOptionalFiles[i])
		}
	}
	if r.Product == "rke2" && rancher.IsCIS(flags) {
		// rke2 refuses to start with profile: cis until the etcd user and CIS sysctls exist.
		out, err := onNode(ip, cisHostPrep, 2*time.Minute)
		logCommand("Prepare "+ip+" for the rke2 CIS profile", cisHostPrep, out, err)
		Expect(err).NotTo(HaveOccurred(), "prepare %s for the rke2 CIS profile", ip)
	}
	content, err := rancher.NodeConfig(flags, owned)
	Expect(err).NotTo(HaveOccurred(), "build %s config for %s", kind, ip)
	if content != "" {
		r.writeProductConfig(ip, content)
	}
}

// cisHostPrep is the rke2 CIS host setup from the hardening guide, as the qa-infra playbook applies it.
const cisHostPrep = `sudo sh -c 'getent passwd etcd >/dev/null || useradd -r -c "etcd user" -s /sbin/nologin -M etcd -U
printf "%s\n" vm.panic_on_oom=0 vm.overcommit_memory=1 kernel.panic=10 kernel.panic_on_oops=1 \
  kernel.keys.root_maxbytes=25000000 > /etc/sysctl.d/60-rke2-cis.conf && systemctl restart systemd-sysctl'`

// fetchOptionalFile downloads one OPTIONAL_FILES entry, already validated by rancher.ParseOptionalFiles.
func fetchOptionalFile(ip string, f *rancher.OptionalFile) {
	dest := resources.ShellQuote(f.Dest)
	cmd := "sudo mkdir -p " + resources.ShellQuote(filepath.Dir(f.Dest)) +
		" && sudo curl -sfL --retry 3 -o " + dest + " " + resources.ShellQuote(f.URL) + " && sudo chmod 644 " + dest
	if f.SHA256 != "" {
		cmd += " && echo " + resources.ShellQuote(f.SHA256+"  "+f.Dest) + " | sudo sha256sum -c -"
	}
	out, err := onNode(ip, cmd, 2*time.Minute)
	logCommand("Fetch optional file "+f.Dest+" on "+ip, cmd, out, err)
	Expect(err).NotTo(HaveOccurred(), "fetch optional file %s on %s", f.Dest, ip)
}

// writeProductConfig writes /etc/rancher/<product>/config.yaml over stdin so the join token stays off
// command lines; logNodeConfigs logs the redacted result.
func (r *RancherDay1) writeProductConfig(ip, content string) {
	dir := "/etc/rancher/" + r.Product
	file := dir + "/config.yaml"
	cmd := "sudo mkdir -p " + dir + " && sudo tee " + file + " >/dev/null && sudo chmod 600 " + file
	_, err := resources.RunCommandOnNodeWithStdin(cmd, ip, strings.NewReader(content))
	logCommand("Write "+file+" on "+ip, cmd, "", err)
	Expect(err).NotTo(HaveOccurred(), "write %s config on %s", r.Product, ip)
}

// logNodeConfigs logs, at debug level, the redacted product config of every created node whose name has prefix.
func (r *RancherDay1) logNodeConfigs(prefix string) {
	names := make([]string, 0, len(r.nodeIPs))
	for name := range r.nodeIPs {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		resources.LogLevel("debug", "%s config on %s (%s), secrets redacted:\n%s",
			r.Product, name, r.nodeIPs[name], r.nodeConfig(r.nodeIPs[name]))
	}
}

// nodeConfig returns the node's config.yaml and config.yaml.d files with secret values masked.
func (r *RancherDay1) nodeConfig(ip string) string {
	dir := "/etc/rancher/" + r.Product
	list, err := onNode(ip, "sudo sh -c 'ls "+dir+"/config.yaml "+dir+"/config.yaml.d/*.yaml 2>/dev/null; true'",
		time.Minute)
	if err != nil {
		return "list config files: " + err.Error()
	}
	var b strings.Builder
	for _, file := range strings.Fields(list) {
		raw, cerr := onNode(ip, "sudo cat "+resources.ShellQuote(file), time.Minute)
		if cerr == nil {
			raw, cerr = rancher.RedactConfig(raw)
		}
		if cerr != nil {
			raw = "unavailable: " + cerr.Error()
		}
		fmt.Fprintf(&b, "== %s\n%s\n", file, strings.TrimSpace(raw))
	}
	if b.Len() == 0 {
		return "no config files"
	}

	return b.String()
}

// CheckImportUpgradeDropdown screenshots the imported cluster's edit dropdown and checks the version under test is offered.
func (r *RancherDay1) CheckImportUpgradeDropdown() {
	r.requireImport()
	r.checkDropdown(clusterListPath+"/"+rancher.FleetNamespace+"/"+day1ImportCluster+"?mode=edit",
		importedSelect, "import-upgrade", r.Version)
}

// UpgradeImported moves the imported cluster to the version under test through Rancher's version management.
func (r *RancherDay1) UpgradeImported() {
	r.requireImport()
	field := r.Product + "Config" // k3sConfig or rke2Config on the management cluster

	// Rancher fills <product>Config once it has detected the distro; patching earlier would race it.
	Eventually(func() (string, error) {
		return rancherKubectl("get", "clusters.management.cattle.io", r.importID,
			"-o", "jsonpath={.spec."+field+".kubernetesVersion}")
	}, "10m", "15s").ShouldNot(BeEmpty(), "rancher never detected %s on %s", r.Product, day1ImportCluster)

	annotate := []string{
		"annotate", "--overwrite", "clusters.management.cattle.io", r.importID,
		"rancher.io/imported-cluster-version-management=true",
	}
	out, err := rancherKubectl(annotate...)
	logCommand("Enable version management on "+day1ImportCluster, kubectlLine(annotate...), out, err)
	Expect(err).NotTo(HaveOccurred(), "enable version management on %s", day1ImportCluster)
	patch := []string{
		"patch", "clusters.management.cattle.io", r.importID, "--type=merge",
		"-p", fmt.Sprintf(`{"spec":{%q:{"kubernetesVersion":%q}}}`, field, r.Version),
	}
	out, err = rancherKubectl(patch...)
	logCommand("Upgrade "+day1ImportCluster+" to "+r.Version, kubectlLine(patch...), out, err)
	Expect(err).NotTo(HaveOccurred(), "request upgrade of %s to %s", day1ImportCluster, r.Version)

	r.waitClusterVersion(day1ImportCluster, r.importID, r.importKubectlIP, r.Version, len(r.ImportNodes), "40m")
	r.checkCNI(day1ImportCluster, r.importKubectlIP, r.ImportCNI)
	r.openAndShoot(clusterListPath, day1ImportCluster, "imported-upgraded-"+r.Version)
}

// CollectDebug saves the failure, Rancher, Kubernetes and node logs plus a screenshot for a failed spec.
func (r *RancherDay1) CollectDebug(spec, failure string) {
	r.debugRuns++
	dir := filepath.Join(r.artifactsDir, "debug", fmt.Sprintf("%02d", r.debugRuns))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		resources.LogLevel("error", "create debug dir: %v", err)
		return
	}
	save := func(name, out string, err error) {
		if err != nil {
			out += "\nERROR: " + err.Error()
		}
		if werr := os.WriteFile(filepath.Join(dir, name), []byte(out), 0o600); werr != nil {
			resources.LogLevel("error", "write %s: %v", name, werr)
		}
	}

	save("spec.txt", spec+"\n\n"+failure+"\n", nil)
	rancherLogs, err := rancherKubectl("logs", "-n", "cattle-system", "-l", "app=rancher", "--tail=500", "--prefix")
	save("rancher.log", rancherLogs, err)
	for name, args := range map[string][]string{
		"provisioning-clusters.yaml": {"get", "clusters.provisioning.cattle.io", "-n", rancher.FleetNamespace, "-o", "yaml"},
		"management-clusters.yaml":   {"get", "clusters.management.cattle.io", "-o", "yaml"},
		"rkecontrolplanes.yaml":      {"get", "rkecontrolplanes.rke.cattle.io", "-n", rancher.FleetNamespace, "-o", "yaml"},
		"machines.txt":               {"get", "machines.cluster.x-k8s.io", "-n", rancher.FleetNamespace, "-o", "wide"},
		"etcdsnapshots.txt":          {"get", "etcdsnapshots.rke.cattle.io", "-n", rancher.FleetNamespace},
		"events.txt":                 {"get", "events", "-n", rancher.FleetNamespace, "--sort-by=.lastTimestamp"},
		"cattle-system-pods.txt":     {"get", "pods", "-n", "cattle-system", "-o", "wide"},
		"machines.yaml":              {"get", "machines.cluster.x-k8s.io", "-n", rancher.FleetNamespace, "-o", "yaml"},
		"local-nodes.txt":            {"get", "nodes", "-o", "wide"},
		"local-pods.txt":             {"get", "pods", "-A", "-o", "wide"},
		"apps.txt": {
			"get", "apps.catalog.cattle.io", "-A", "-o",
			"custom-columns=NAMESPACE:.metadata.namespace,NAME:.metadata.name,STATE:.status.summary.state," +
				"VERSION:.spec.chart.metadata.version",
		},
		"rancher-webhook.log": {"logs", "-n", "cattle-system", "-l", "app=rancher-webhook", "--tail=300", "--prefix"},
		"settings.txt": {
			"get", "settings.management.cattle.io", "server-url", "server-version", "rke-metadata-config",
			"k3s-default-version", "rke2-default-version", "imported-cluster-version-management",
			"-o", "custom-columns=NAME:.metadata.name,VALUE:.value",
		},
	} {
		out, kerr := rancherKubectl(args...)
		save(name, out, kerr)
	}

	r.saveNodeDebug(save)
	r.saveBrowserDebug(spec)

	lines := strings.Split(strings.TrimSpace(rancherLogs), "\n")
	resources.LogLevel("info", "Debug data for %q saved to %s; last rancher log lines:\n%s",
		spec, dir, strings.Join(lines[max(0, len(lines)-40):], "\n"))
}

func (r *RancherDay1) saveNodeDebug(save func(name, out string, err error)) {
	// Separate journals: the product's webhook warnings can otherwise push the agent's errors out.
	agentJournal := "sudo journalctl -u rancher-system-agent -n 2000 --no-pager"
	productJournal := fmt.Sprintf("sudo journalctl -u %[1]s -u %[1]s-server -u %[1]s-agent -n 400 --no-pager", r.Product)
	for name, ip := range r.nodeIPs {
		out, err := onNode(ip, agentJournal, time.Minute)
		save(name+"-system-agent-journal.log", out, err)
		out, err = onNode(ip, productJournal, time.Minute)
		save(name+"-"+r.Product+"-journal.log", out, err)
		save(name+"-"+r.Product+"-config.txt", r.nodeConfig(ip), nil)
		if strings.HasPrefix(name, "day1-custom-") {
			out, err = onNode(ip, agentPathReport, time.Minute)
			save(name+"-system-agent-path.txt", out, err)
		}
	}

	kubectl := downstreamKubectl(r.Product)
	downstream := map[string]string{
		"cluster-agent.log": kubectl + " logs -n cattle-system -l app=cattle-cluster-agent --tail=300",
		"nodes.txt":         kubectl + " get nodes -o wide",
		"pods.txt":          kubectl + " get pods -A -o wide",
		// Rancher upgrades imported clusters with system-upgrade-controller plans.
		"upgrade-plans.yaml": kubectl + " get plans.upgrade.cattle.io -A -o yaml",
		"upgrade-jobs.txt":   kubectl + " get jobs -n cattle-system -o wide",
		"upgrade-pods.txt":   kubectl + " describe pods -n cattle-system -l upgrade.cattle.io/plan",
		"suc.log":            kubectl + " logs -n cattle-system deploy/system-upgrade-controller --tail=300",
		// The downstream rancher-webhook fails closed; its scheduling events explain a stuck restore.
		"webhook-pods.txt": kubectl + " describe pods -n cattle-system -l app=rancher-webhook",
	}
	for label, ip := range map[string]string{"custom": r.customKubectlIP, "import": r.importKubectlIP} {
		if ip == "" {
			continue
		}
		for file, cmd := range downstream {
			out, err := onNode(ip, cmd, time.Minute)
			save(label+"-"+file, out, err)
		}
	}
}

func (r *RancherDay1) saveBrowserDebug(spec string) {
	if r.browser == nil {
		return
	}
	// The open page is whatever the last UI step left, so it only explains UI failures;
	// a fresh cluster list shows every cluster's state and version when the failure happened.
	r.failureShot("FAILED-" + spec + "-page")
	if err := r.browser.Open(clusterListPath, "local", 2*time.Minute); err != nil {
		resources.LogLevel("warn", "open cluster list for failure screenshot: %v", err)
	} else {
		r.failureShot("FAILED-" + spec + "-clusters")
	}
	if _, err := r.browser.SaveConsole(fmt.Sprintf("debug-%02d", r.debugRuns)); err != nil {
		resources.LogLevel("warn", "save browser console: %v", err)
	}
}

func (r *RancherDay1) failureShot(name string) {
	if path, err := r.browser.Screenshot(name); err != nil {
		resources.LogLevel("warn", "failure screenshot %s: %v", name, err)
	} else {
		resources.LogLevel("info", "Failure screenshot: %s", path)
	}
}

// Cleanup ends the test session and, when destroying, terminates the downstream EC2 nodes created by this run.
// When kept, it revokes the API token, optionally forces a password change and records how to reach Rancher.
func (r *RancherDay1) Cleanup(destroy bool) {
	if r.browser != nil {
		r.browser.Close()
	}
	if r.api != nil {
		if err := r.api.Logout(context.Background()); err != nil {
			resources.LogLevel("warn", "%v", err)
		}
	}

	ids := aws.TrackedInstanceIDs()
	if !destroy {
		if r.ForcePasswordChange && r.adminUser != "" {
			if err := setMustChangePassword(r.adminUser, true); err != nil {
				resources.LogLevel("error", "force admin password change: %v", err)
			}
		}
		r.writeAccessFile(ids...)
		if len(ids) > 0 {
			resources.LogLevel("info", "Keeping downstream EC2 instances (destroy=false): %s", strings.Join(ids, " "))
		}

		return
	}
	if len(ids) == 0 {
		return
	}
	if r.awsClient == nil {
		resources.LogLevel("error", "no AWS client; downstream instances may leak: %v", ids)
		return
	}
	r.terminateDownstream(ids)
}

// terminateDownstream terminates the custom and imported cluster nodes in parallel and waits until
// each is gone; any it can't confirm stay in the run's tracked-instances file for destroy.sh.
func (r *RancherDay1) terminateDownstream(ids []string) {
	resources.LogLevel("info", "Terminating %d downstream EC2 instances created for the day-1 clusters: %s",
		len(ids), strings.Join(ids, " "))
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			errs[i] = r.awsClient.TerminateInstanceByIDAndWait(id)
		}(i, id)
	}
	wg.Wait()

	var gone, left []string
	for i, id := range ids {
		if errs[i] != nil {
			left = append(left, id)
			resources.LogLevel("error", "downstream instance %s not confirmed terminated: %v", id, errs[i])
		} else {
			gone = append(gone, id)
		}
	}
	if err := r.awsClient.ForgetInstances(gone...); err != nil {
		resources.LogLevel("warn", "update tracked-instances file: %v", err)
	}
	if len(left) > 0 {
		resources.LogLevel("error", "downstream instances left for destroy.sh to retry: %s", strings.Join(left, " "))
		return
	}
	resources.LogLevel("info", "All %d downstream EC2 instances terminated", len(gone))
}

// writeAccessFile records the Rancher URL and admin login in a 0600 file; only its path is logged.
func (r *RancherDay1) writeAccessFile(keptInstances ...string) {
	if r.adminPassword == "" {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Rancher URL: %s\nUsername:    admin\nPassword:    %s\n", r.baseURL, r.adminPassword)
	if r.ForcePasswordChange {
		b.WriteString("Rancher asks for a new password at the first UI login after the run.\n")
	}
	if len(keptInstances) > 0 {
		fmt.Fprintf(&b, "Downstream EC2 instances kept (terminate when done): %s\n", strings.Join(keptInstances, " "))
	}

	path := filepath.Join(r.artifactsDir, "rancher-access.txt")
	err := os.MkdirAll(r.artifactsDir, 0o700)
	if err == nil {
		err = os.WriteFile(path, []byte(b.String()), 0o600)
	}
	if err != nil {
		resources.LogLevel("error", "write rancher access file: %v", err)
		return
	}
	resources.LogLevel("info", "Rancher URL %s; admin login saved to %s", r.baseURL, path)
}

func setMustChangePassword(user string, value bool) error {
	_, err := rancherKubectl("patch", "users.management.cattle.io", user, "--type=merge",
		"-p", fmt.Sprintf(`{"mustChangePassword":%t}`, value))

	return err
}

func (r *RancherDay1) requireAPI() {
	if r.api == nil || r.browser == nil {
		Skip("rancher session was not established")
	}
}

// requireProvisionRun skips the provision workflow (and its snapshot/restore) when the run deselected it.
func (r *RancherDay1) requireProvisionRun() {
	if !r.RunProvision {
		Skip("provision workflow not selected (runProvision=false)")
	}
	r.requireAPI()
}

// requireImportRun skips the import+upgrade workflow when the run deselected it.
func (r *RancherDay1) requireImportRun() {
	if !r.RunImport {
		Skip("import+upgrade workflow not selected (runImport=false)")
	}
	r.requireAPI()
}

// requireSnapshotRun skips the etcd snapshot/restore steps when the run deselected them, e.g. GA post-release.
func (r *RancherDay1) requireSnapshotRun() {
	if !r.RunSnapshot {
		Skip("etcd snapshot/restore not selected (runSnapshot=false)")
	}
	r.requireCustom()
}

func (r *RancherDay1) requireCustom() {
	r.requireProvisionRun()
	if !r.customReady {
		Skip("custom cluster was not provisioned")
	}
}

func (r *RancherDay1) requireImport() {
	r.requireImportRun()
	if r.importID == "" {
		Skip("standalone cluster was not imported")
	}
}

func (r *RancherDay1) checkDropdown(path, selector, label, want string) {
	Expect(r.browser.Open(path, "Kubernetes Version", 3*time.Minute)).To(Succeed())
	options, err := r.browser.DropdownOptions(selector, want, time.Minute)
	Expect(err).NotTo(HaveOccurred())
	shot, err := r.browser.Screenshot(label + "-dropdown-" + want)
	Expect(err).NotTo(HaveOccurred())
	resources.LogLevel("info", "%s dropdown (%s): %v", label, shot, options)
	// Reopening the same #basic URL doesn't reload, so a menu left open covers the next field.
	Expect(r.browser.CloseDropdown(10 * time.Second)).To(Succeed())
	Expect(options).To(ContainElement(ContainSubstring(want)), "%s dropdown is missing %s", label, want)
}

func (r *RancherDay1) openAndShoot(path, waitText, name string) {
	Expect(r.browser.Open(path, waitText, 3*time.Minute)).To(Succeed())
	shot, err := r.browser.Screenshot(name)
	Expect(err).NotTo(HaveOccurred())
	resources.LogLevel("info", "Screenshot: %s", shot)
}

func createRancherCluster(name, version, cni string) string {
	manifest, err := rancher.ClusterManifest(name, version, cni)
	Expect(err).NotTo(HaveOccurred())
	f, err := os.CreateTemp("", name+"-*.json")
	Expect(err).NotTo(HaveOccurred())
	defer os.Remove(f.Name())
	_, err = f.WriteString(manifest)
	Expect(err).NotTo(HaveOccurred())
	Expect(f.Close()).To(Succeed())

	// The webhook validating clusters can still be restarting right after Rancher's first start.
	attempt := 0
	Eventually(func() error {
		attempt++
		out, applyErr := rancherKubectl("apply", "-f", f.Name())
		logCommand(fmt.Sprintf("Create rancher cluster %s (attempt %d)", name, attempt),
			"kubectl apply -f - <<EOF\n"+manifest+"\nEOF", out, applyErr)

		return applyErr
	}, "5m", "10s").Should(Succeed(), "create rancher cluster %s", name)

	var id string
	Eventually(func() string {
		id, _ = rancherKubectl("get", "clusters.provisioning.cattle.io", "-n", rancher.FleetNamespace, name,
			"-o", "jsonpath={.status.clusterName}")
		return id
	}, "5m", "10s").ShouldNot(BeEmpty(), "rancher never assigned a management cluster to %s", name)
	resources.LogLevel("info", "Rancher cluster %s is %s", name, id)

	return id
}

// registrationToken waits until Rancher has generated the command need returns for clusterID.
func (r *RancherDay1) registrationToken(clusterID, what string,
	need func(*rancher.RegistrationToken) string,
) *rancher.RegistrationToken {
	var token *rancher.RegistrationToken
	Eventually(func() error {
		raw, err := rancherKubectl("get", "clusterregistrationtokens.management.cattle.io", "-n", clusterID, "-o", "json")
		if err != nil {
			return err
		}
		if token, err = rancher.ParseRegistrationToken(raw); err != nil {
			return err
		}
		if token.NeedsSecret() {
			encoded, serr := rancherKubectl("get", "secret", "-n", clusterID, token.TokenSecretName,
				"-o", "jsonpath={.data.token}")
			if serr != nil {
				return fmt.Errorf("read registration token secret: %w", serr)
			}
			value, derr := base64.StdEncoding.DecodeString(encoded)
			if derr != nil || len(value) == 0 {
				return fmt.Errorf("registration token secret %s has no token", token.TokenSecretName)
			}
			token.Fill(string(value))
		}
		if need(token) == "" {
			return fmt.Errorf("registration token has no %s yet", what)
		}

		return nil
	}, "5m", "10s").Should(Succeed(), "%s for %s", what, clusterID)
	r.browser.AddSecrets(token.Secrets()...)

	return token
}

// createNodes launches one EC2 instance per suffix and returns public and private IPs in suffix order.
func (r *RancherDay1) createNodes(suffixes ...string) (ips, privateIPs []string) {
	if r.awsClient == nil {
		client, err := aws.AddClient(r.cluster)
		Expect(err).NotTo(HaveOccurred(), "create AWS client for downstream nodes")
		Expect(client.UseInstanceSSHKey(context.Background(), r.cluster.ServerIPs[0])).To(Succeed())
		r.awsClient = client
	}

	for _, suffix := range suffixes {
		// One call per node: CreateInstances returns IPs in completion order, not name order.
		public, private, _, err := r.awsClient.CreateInstances(r.ResourceName + "-" + suffix)
		Expect(err).NotTo(HaveOccurred(), "create %s node", suffix)
		ips, privateIPs = append(ips, public[0]), append(privateIPs, private[0])
		r.nodeIPs[suffix] = public[0]
	}
	for _, ip := range ips {
		Expect(resources.WaitForSSHReadyWithTimeout(ip, 10*time.Minute)).To(Succeed())
	}

	return ips, privateIPs
}

func (r *RancherDay1) waitClusterVersion(name, id, kubectlIP, version string, nodes int, timeout string) {
	var last string
	var pullSince time.Time
	what := fmt.Sprintf("Waiting for %s on %s (%d nodes)", name, version, nodes)
	Eventually(func(g Gomega) {
		pulls := r.upgradeImagePullFailures(kubectlIP)
		switch {
		case len(pulls) == 0:
			pullSince = time.Time{}
		case pullSince.IsZero():
			pullSince = time.Now()
		case time.Since(pullSince) > upgradePullGrace:
			StopTrying(fmt.Sprintf("%s upgrade pods cannot pull their image for %s:\n%s",
				name, upgradePullGrace, strings.Join(pulls, "\n"))).Now()
		}
		ready, err := rancherKubectl("get", "clusters.provisioning.cattle.io", "-n", rancher.FleetNamespace, name,
			"-o", "jsonpath={.status.ready}")
		g.Expect(err).NotTo(HaveOccurred())
		reported, _ := rancherKubectl("get", "clusters.management.cattle.io", id,
			"-o", "jsonpath={.status.version.gitVersion}")
		kubelets, nodeErr := onNode(kubectlIP, downstreamKubectl(r.Product)+" get nodes -o jsonpath="+
			"'{range .items[*]}{.metadata.name}={.status.nodeInfo.kubeletVersion}="+
			"{.status.conditions[?(@.type==\"Ready\")].status} {end}'", time.Minute)
		logChange(&last, what, fmt.Sprintf("ready=%s rancher=%s nodes=[%s]", ready, reported, strings.TrimSpace(kubelets)))

		g.Expect(ready).To(Equal("true"), "%s not ready", name)
		g.Expect(rancher.VersionMatches(reported, version)).To(BeTrue(), "rancher reports %s at %q", name, reported)
		g.Expect(nodeErr).NotTo(HaveOccurred())
		// Rancher's status.ready stays true once set, so recovery after a restore or upgrade needs node Ready.
		g.Expect(checkNodes(kubelets, version, nodes)).To(Succeed(), "%s nodes", name)
	}, timeout, "20s").Should(Succeed(), "%s did not become ready on %s", name, version)
	resources.LogLevel("info", "%s is ready on %s with %d nodes", name, version, nodes)
}

// upgradePullGrace lets a transient registry error recover before a missing upgrade image fails the wait.
const upgradePullGrace = 5 * time.Minute

// upgradeImagePullFailures lists the downstream SUC upgrade pods stuck pulling their image; errors count as none.
func (r *RancherDay1) upgradeImagePullFailures(kubectlIP string) []string {
	out, err := onNode(kubectlIP, downstreamKubectl(r.Product)+
		" get pods -n cattle-system -l upgrade.cattle.io/plan -o json", time.Minute)
	if err != nil {
		return nil
	}
	pulls, err := imagePullFailures(out)
	if err != nil {
		resources.LogLevel("debug", "parse upgrade pods: %v", err)
	}

	return pulls
}

// imagePullFailures returns "pod: image: reason: message" for containers waiting on an image pull.
func imagePullFailures(podsJSON string) ([]string, error) {
	type status struct {
		Image string `json:"image"`
		State struct {
			Waiting struct{ Reason, Message string } `json:"waiting"`
		} `json:"state"`
	}
	var list struct {
		Items []struct {
			Metadata struct{ Name string } `json:"metadata"`
			Status   struct {
				Init       []status `json:"initContainerStatuses"`
				Containers []status `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(podsJSON), &list); err != nil {
		return nil, err
	}
	var pulls []string
	for _, pod := range list.Items {
		for _, c := range append(pod.Status.Init, pod.Status.Containers...) {
			switch w := c.State.Waiting; w.Reason {
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "ErrImageNeverPull":
				pulls = append(pulls, fmt.Sprintf("%s: %s: %s: %s", pod.Metadata.Name, c.Image, w.Reason, w.Message))
			}
		}
	}

	return pulls, nil
}

// agentPathReport shows how rancher-system-agent resolves the plan's bare `k3s`/`rke2` command.
// On a /usr/local mount (SLES btrfs subvolume) the agent installs to /opt and writes a PATH into
// its env file; only PATH lines are printed, since that file can also hold proxy credentials.
const agentPathReport = `sudo sh -c '
echo "== unit"; systemctl cat rancher-system-agent 2>&1 | grep -E "ExecStart|EnvironmentFile"
echo "== agent process PATH"; pid=$(systemctl show -p MainPID --value rancher-system-agent)
if [ "${pid:-0}" -gt 0 ]; then tr "\0" "\n" < "/proc/$pid/environ" | grep "^PATH="; else echo "agent not running"; fi
echo "== env file PATH"; grep -h "^PATH=" /etc/systemd/system/rancher-system-agent.env 2>/dev/null || echo "none"
echo "== /usr/local mount"; findmnt -no SOURCE,FSTYPE,OPTIONS /usr/local 2>/dev/null || echo "not a separate mount"
echo "== binaries"; ls -l /usr/local/bin/k3s /usr/local/bin/rke2 /usr/bin/rke2 /opt/bin/k3s /opt/rke2/bin/rke2 2>&1'`

// systemAgentErrors returns the instructions the custom nodes' rancher-system-agent failed to run
// in the last hour, e.g. `exec: "k3s": executable file not found in $PATH`.
func (r *RancherDay1) systemAgentErrors() string {
	var lines []string
	for name, ip := range r.nodeIPs {
		if !strings.HasPrefix(name, "day1-custom-") {
			continue
		}
		out, err := onNode(ip, `sudo journalctl -u rancher-system-agent --since "-1h" --no-pager |`+
			` grep -E "error executing instruction|level=error" | tail -n 5`, time.Minute)
		if err != nil {
			lines = append(lines, fmt.Sprintf("%s (%s): could not read journal: %v", name, ip, err))
		} else if out = strings.TrimSpace(out); out != "" {
			lines = append(lines, fmt.Sprintf("%s (%s):\n%s", name, ip, out))
		}
	}
	if len(lines) == 0 {
		return "none found"
	}
	sort.Strings(lines)

	return strings.Join(lines, "\n")
}

// checkCNI checks an rke2 cluster deploys exactly the CNI it was created with, through rke2's HelmCharts.
func (r *RancherDay1) checkCNI(name, kubectlIP, cni string) {
	if r.Product != "rke2" {
		return
	}
	cmd := downstreamKubectl(r.Product) + " get helmcharts.helm.cattle.io -n kube-system" +
		" -o jsonpath='{.items[*].metadata.name}'"
	var charts string
	Eventually(func() error {
		out, err := onNode(kubectlIP, cmd, time.Minute)
		if err != nil {
			return err
		}
		charts = strings.TrimSpace(out)

		return rancher.CheckCNICharts(cni, strings.Fields(charts))
	}, "5m", "15s").Should(Succeed(), "%s does not run cni %s", name, cni)
	resources.LogLevel("info", "%s runs cni %s (kube-system HelmCharts: %s)", name, cni, charts)
}

// checkNodes checks a "name=kubeletVersion=readyStatus ..." listing has count nodes, all on version and Ready.
func checkNodes(listing, version string, count int) error {
	entries := strings.Fields(listing)
	if len(entries) != count {
		return fmt.Errorf("%d nodes, want %d: [%s]", len(entries), count, listing)
	}
	for _, entry := range entries {
		parts := strings.SplitN(entry, "=", 3)
		if len(parts) != 3 {
			return fmt.Errorf("unexpected node entry %q", entry)
		}
		if !rancher.VersionMatches(parts[1], version) {
			return fmt.Errorf("node %s still on %s", parts[0], parts[1])
		}
		if parts[2] != "True" {
			return fmt.Errorf("node %s on %s is not Ready (Ready=%q)", parts[0], parts[1], parts[2])
		}
	}

	return nil
}

// bumpGeneration sets spec.rkeConfig.<field> to body (holding one %d) with the next generation and returns it.
func bumpGeneration(field, body string) int {
	raw, err := rancherKubectl("get", "clusters.provisioning.cattle.io", "-n", rancher.FleetNamespace, day1CustomCluster,
		"-o", "jsonpath={.spec.rkeConfig."+field+".generation}")
	Expect(err).NotTo(HaveOccurred())
	current := 0
	if strings.TrimSpace(raw) != "" {
		current, err = strconv.Atoi(strings.TrimSpace(raw))
		Expect(err).NotTo(HaveOccurred(), "parse %s generation %q", field, raw)
	}

	gen := current + 1
	patch := fmt.Sprintf(`{"spec":{"rkeConfig":{%q:`+body+`}}}`, field, gen)
	args := []string{
		"patch", "clusters.provisioning.cattle.io", "-n", rancher.FleetNamespace, day1CustomCluster,
		"--type=merge", "-p", patch,
	}
	out, err := rancherKubectl(args...)
	logCommand(fmt.Sprintf("Request %s generation %d on %s", field, gen, day1CustomCluster), kubectlLine(args...), out, err)
	Expect(err).NotTo(HaveOccurred(), "request %s generation %d", field, gen)

	return gen
}

// waitControlPlane waits until done; once failed is true Rancher has given up on the request,
// so it stops at once and reports what the custom nodes' system agents logged.
func (r *RancherDay1) waitControlPlane(what, timeout string, done, failed func(*rancher.ControlPlane) bool) {
	var last, phases string
	var phaseSince time.Time
	Eventually(func(g Gomega) {
		raw, err := rancherKubectl("get", "rkecontrolplanes.rke.cattle.io", "-n", rancher.FleetNamespace,
			day1CustomCluster, "-o", "json")
		g.Expect(err).NotTo(HaveOccurred())
		cp, err := rancher.ParseControlPlane(raw)
		g.Expect(err).NotTo(HaveOccurred())
		logChange(&last, "Waiting for "+what+" on "+day1CustomCluster, fmt.Sprintf("create=%s restore=%s ready=%v",
			cp.Status.ETCDSnapshotCreatePhase, cp.Status.ETCDSnapshotRestorePhase, cp.Ready()))
		if failed(cp) {
			StopTrying(fmt.Sprintf("rancher reports %s Failed on %s; rancher-system-agent errors:\n%s",
				what, day1CustomCluster, r.systemAgentErrors())).Now()
		}
		if now := fmt.Sprintf("create=%s restore=%s", cp.Status.ETCDSnapshotCreatePhase,
			cp.Status.ETCDSnapshotRestorePhase); now != phases {
			phases, phaseSince = now, time.Time{}
		}
		if heldFor(&phaseSince, !done(cp), time.Now()) > phaseStall {
			StopTrying(fmt.Sprintf("%s on %s stuck at %s for %s; rancher: %q; downstream rancher-webhook pods:\n%s",
				what, day1CustomCluster, phases, phaseStall, cp.ReadyMessage(), r.customWebhookPods())).Now()
		}
		g.Expect(done(cp)).To(BeTrue(), "%s not finished: create=%s restore=%s ready=%v", what,
			cp.Status.ETCDSnapshotCreatePhase, cp.Status.ETCDSnapshotRestorePhase, cp.Ready())
	}, timeout, "20s").Should(Succeed(), "%s on %s", what, day1CustomCluster)
}

// phaseStall bounds one snapshot/restore phase; each normally takes minutes. A restore whose only worker is
// stopped can wait forever for the cluster agent (k3s, archive 23), behind the fail-closed downstream webhook.
const phaseStall = 15 * time.Minute

// customWebhookPods shows where the custom cluster's rancher-webhook runs, since it fails closed when it can't.
func (r *RancherDay1) customWebhookPods() string {
	out, err := onNode(r.customKubectlIP, downstreamKubectl(r.Product)+
		" get pods -n cattle-system -l app=rancher-webhook -o wide", time.Minute)
	if err != nil {
		return "unavailable: " + err.Error()
	}

	return out
}

func listSnapshots() string {
	raw, err := rancherKubectl("get", "etcdsnapshots.rke.cattle.io", "-n", rancher.FleetNamespace,
		"-l", "rke.cattle.io/cluster-name="+day1CustomCluster, "-o", "json")
	Expect(err).NotTo(HaveOccurred(), "list etcd snapshots")

	return raw
}

func onNode(ip, cmd string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	return resources.RunCommandOnNodeContext(ctx, cmd, ip)
}

// CheckReleaseArtifacts runs release_checks.sh for version before any infrastructure is created. It checks
// the GitHub assets, Docker Hub images and Prime registry: the staging registry for an RC, registry.rancher.com for GA.
// A non-empty rpmTargets (see RPMTargets) also checks those signed RPM repositories.
func CheckReleaseArtifacts(script, version, rpmTargets string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	return resources.RunHostArgsCombinedContext(ctx, "env", "RPM_TARGETS="+rpmTargets, "sh", script, "-v", version)
}

// RPMTargets returns the RPM repository ("distro/arch") the rke2 installer reads on nodeOS, or "" when it
// installs the tarball. It mirrors rke2 install.sh: rpm by default on RHEL-family and SLES 16, tar elsewhere.
func RPMTargets(product, nodeOS, arch, installMethod string) string {
	method := strings.ToLower(strings.TrimSpace(installMethod))
	if product != "rke2" || method == "tar" {
		return ""
	}
	name := strings.ToLower(strings.TrimSpace(nodeOS))
	major := strings.TrimLeft(name, "abcdefghijklmnopqrstuvwxyz-_")
	var infix string
	var rpmByDefault bool
	switch {
	case strings.HasPrefix(name, "sles"):
		infix, rpmByDefault = "slemicro", strings.HasPrefix(major, "16")
	case strings.Contains(name, "micro") && strings.HasPrefix(name, "sl"):
		infix = "slemicro"
	case strings.HasPrefix(name, "opensuse"), strings.HasPrefix(name, "microos"):
		infix = "microos"
	case strings.HasPrefix(name, "rhel"), strings.HasPrefix(name, "rocky"), strings.HasPrefix(name, "centos"),
		strings.HasPrefix(name, "oracle"), strings.HasPrefix(name, "alma"), strings.HasPrefix(name, "amazon"):
		major, _, _ = strings.Cut(major, ".")
		if major != "7" && major != "8" && major != "9" && major != "10" {
			major = "8" // install.sh falls back to centos/8, e.g. for Amazon Linux 2023
		}
		infix, rpmByDefault = "centos/"+major, true
	default:
		return ""
	}
	if method != "rpm" && !rpmByDefault {
		return ""
	}
	rpmArch := "x86_64"
	if a := strings.ToLower(arch); a == "arm64" || a == "aarch64" {
		rpmArch = "aarch64"
	}

	return infix + "/" + rpmArch
}

// registerTimeout bounds system-agent-install.sh, whose retry loops otherwise wait for Rancher for hours.
const registerTimeout = 15 * time.Minute

// onNodeStdin feeds script to "sudo sh -s"; on failure the output so far comes back with the error.
func onNodeStdin(ip, script string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	return resources.RunCommandOnNodeWithStdinContext(ctx, "sudo sh -s", ip, strings.NewReader(script+"\n"))
}

// rancherKubectl runs kubectl against the Rancher local cluster without logging arguments or output.
func rancherKubectl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	args = append([]string{"--kubeconfig=" + resources.KubeConfigFile}, args...)
	out, err := resources.RunHostArgsQuietContext(ctx, "kubectl", args...)

	return strings.TrimSpace(out), err
}

// logCommand logs a command the workflow ran and the tail of its output or its error.
// Callers pass commands and output with every secret already redacted.
func logCommand(where, cmd, out string, err error) {
	if err != nil {
		resources.LogLevel("warn", "%s: $ %s\nfailed: %v\n%s", where, cmd, err, tailLines(strings.TrimSpace(out), 40))
		return
	}
	resources.LogLevel("info", "%s: $ %s\n%s", where, cmd, tailLines(strings.TrimSpace(out), 40))
}

// tailLines keeps the last n lines, so install scripts don't flood the job log.
func tailLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}

	return fmt.Sprintf("... (%d earlier lines)\n%s", len(lines)-n, strings.Join(lines[len(lines)-n:], "\n"))
}

// logChange logs a long wait's observed state only when it differs from the last one logged.
func logChange(last *string, what, state string) {
	if state != *last {
		*last = state
		resources.LogLevel("info", "%s: %s", what, state)
	}
}

// kubectlLine renders a Rancher-cluster kubectl call for the log; the kubeconfig flag is implied.
func kubectlLine(args ...string) string {
	return "kubectl " + strings.Join(args, " ")
}

// waitRancherWebhook waits for rancher-webhook, which Rancher installs shortly after its own pods
// are ready; until it serves, the fail-closed webhook rejects every cluster create and patch.
func waitRancherWebhook() { waitDeployment("rancher-webhook", "10m") }

// waitDeployment waits until a cattle-system deployment has rolled out with every replica ready.
func waitDeployment(name, timeout string) {
	Eventually(func(g Gomega) {
		out, err := rancherKubectl("get", "deployment", "-n", "cattle-system", name,
			"-o", "jsonpath={.status.observedGeneration}/{.metadata.generation} {.status.updatedReplicas}/"+
				"{.status.readyReplicas}/{.spec.replicas}")
		g.Expect(err).NotTo(HaveOccurred(), "%s deployment not created yet", name)
		g.Expect(webhookRolledOut(out)).To(BeTrue(), "%s rollout %q", name, out)
	}, timeout, "10s").Should(Succeed(), "%s never became ready", name)
	resources.LogLevel("info", "%s is ready", name)
}

// waitCattleDeployments waits for every cattle-* deployment (CAPI, fleet, ...), since custom
// node registration stalls while any of Rancher's provisioning controllers is still down.
func waitCattleDeployments(timeout string) {
	var last string
	Eventually(func(g Gomega) {
		out, err := rancherKubectl("get", "deployments", "-A", "-o", "jsonpath={range .items[*]}"+
			"{.metadata.namespace}/{.metadata.name}={.status.readyReplicas}/{.spec.replicas}{\"\\n\"}{end}")
		g.Expect(err).NotTo(HaveOccurred())
		pending := unreadyCattleDeployments(out)
		logChange(&last, "Waiting for cattle deployments", strings.Join(pending, " "))
		g.Expect(pending).To(BeEmpty())
	}, timeout, "15s").Should(Succeed(), "rancher deployments not ready")
}

// rebootQuiet is how long Rancher must run no chart operation before the reboot. Rancher upgrades its
// charts again minutes after install (e.g. when rancher-charts syncs), so one idle sample is not enough.
const rebootQuiet = 3 * time.Minute

// waitRancherIdle waits until every catalog App is deployed (rancher-turtles at the version Rancher defers
// CAPI for) and no helm-operation pod runs, continuously for quiet.
func waitRancherIdle(when string, quiet time.Duration, timeout string) {
	var last string
	var idleSince, stuckSince time.Time
	Eventually(func(g Gomega) {
		apps, err := rancherKubectl("get", "apps.catalog.cattle.io", "-A", "-o", "jsonpath={range .items[*]}"+
			"{.metadata.namespace}/{.metadata.name}={.status.summary.state}@{.spec.chart.metadata.version}{\"\\n\"}{end}")
		g.Expect(err).NotTo(HaveOccurred())
		feature, err := rancherKubectl("get", "features.management.cattle.io", "turtles", "--ignore-not-found",
			"-o", "jsonpath={.spec.value}/{.status.default}")
		g.Expect(err).NotTo(HaveOccurred())
		want, err := rancherKubectl("get", "settings.management.cattle.io", "rancher-turtles-version",
			"--ignore-not-found", "-o", "jsonpath={.value}/{.default}")
		g.Expect(err).NotTo(HaveOccurred())
		pods, err := rancherKubectl("get", "pods", "-n", "cattle-system", "-o",
			"jsonpath={range .items[*]}{.metadata.name}={.status.phase}="+
				"{.status.containerStatuses[?(@.name==\"helm\")].state.terminated.reason}{\"\\n\"}{end}")
		g.Expect(err).NotTo(HaveOccurred())
		unsettled, running := unsettledApps(apps, turtlesVersion(feature, want)), runningHelmOperations(pods)
		busy := append(append([]string{}, unsettled...), running...)
		logChange(&last, "Waiting for Rancher's charts to be idle "+when, strings.Join(busy, " "))
		stuck := stuckReleases(unsettled, running)
		now := time.Now()
		if heldFor(&stuckSince, len(stuck) > 0, now) > stuckReleaseGrace {
			StopTrying(fmt.Sprintf("rancher charts stuck %s with no helm-operation running; Rancher does not retry a "+
				"pending-* release (pkg/catalogv2/system): %s", when, strings.Join(stuck, " "))).Now()
		}
		idle := heldFor(&idleSince, len(busy) == 0, now)
		g.Expect(busy).To(BeEmpty())
		g.Expect(idle).To(BeNumerically(">=", quiet), "charts idle for less than %s", quiet)
	}, timeout, "15s").Should(Succeed(), "rancher charts not idle %s", when)
}

// heldFor returns how long cond has held at consecutive polls, tracking the start in since.
func heldFor(since *time.Time, cond bool, now time.Time) time.Duration {
	if !cond {
		*since = time.Time{}
		return -1
	}
	if since.IsZero() {
		*since = now
	}

	return now.Sub(*since)
}

// stuckReleaseGrace lets a helm-operation pod get scheduled before a pending release counts as stuck.
const stuckReleaseGrace = 5 * time.Minute

// stuckReleases returns the pending-* Apps when no helm-operation is running that could finish them.
func stuckReleases(unsettled, running []string) []string {
	if len(running) > 0 {
		return nil
	}
	var stuck []string
	for _, app := range unsettled {
		if _, rest, _ := strings.Cut(app, "="); strings.HasPrefix(rest, "pending-") {
			stuck = append(stuck, app)
		}
	}

	return stuck
}

// runningHelmOperations returns the helm-operation pods ("name=phase=helmTerminatedReason") whose helm
// container hasn't finished. A failed operation keeps its sidecar, so the pod stays Running after helm exits.
func runningHelmOperations(pods string) []string {
	var running []string
	for _, line := range strings.Fields(pods) {
		name, rest, _ := strings.Cut(line, "=")
		phase, helmTerminated, _ := strings.Cut(rest, "=")
		if !strings.HasPrefix(name, "helm-operation-") {
			continue
		}
		if phase == "Pending" || (phase == "Running" && helmTerminated == "") {
			running = append(running, name+"="+phase)
		}
	}

	return running
}

// readyDownstream returns the day-1 clusters (name -> management id) that are Ready in Rancher now, so a
// cluster an earlier spec left broken isn't blamed on the reboot.
func (r *RancherDay1) readyDownstream(when string) map[string]string {
	ids := map[string]string{}
	if r.customReady {
		ids[day1CustomCluster] = r.customID
	}
	if r.importID != "" {
		ids[day1ImportCluster] = r.importID
	}
	for name, id := range ids {
		if status, _ := clusterReady(id); status != "True" {
			resources.LogLevel("warn", "%s is not Ready in rancher %s (Ready=%q); not checked after it", name, when, status)
			delete(ids, name)
		}
	}

	return ids
}

func clusterReady(id string) (string, error) {
	return rancherKubectl("get", "clusters.management.cattle.io", id,
		"-o", `jsonpath={.status.conditions[?(@.type=="Ready")].status}`)
}

// waitDownstreamReady checks the given clusters (name -> management id) are Ready in Rancher again.
func waitDownstreamReady(ids map[string]string, when string) {
	for name, id := range ids {
		Eventually(func() (string, error) { return clusterReady(id) }, "15m", "15s").
			Should(Equal("True"), "%s not Ready in rancher %s", name, when)
		resources.LogLevel("info", "%s is Ready in rancher %s", name, when)
	}
}

// turtlesVersion returns the rancher-turtles version Rancher waits for, or "" when the feature is off.
// Both inputs are "value/default" pairs; a set value wins over the default.
func turtlesVersion(feature, setting string) string {
	effective := func(pair string) string {
		value, def, _ := strings.Cut(strings.TrimSpace(pair), "/")
		if value != "" {
			return value
		}

		return def
	}
	if effective(feature) != "true" {
		return ""
	}

	return effective(setting)
}

// unsettledApps lists "ns/name=state@version" Apps that are not deployed, plus rancher-turtles
// when wantTurtles is set and that App is missing or on another version.
func unsettledApps(apps, wantTurtles string) []string {
	var pending []string
	turtles := "cattle-turtles-system/rancher-turtles"
	turtlesOK := wantTurtles == ""
	for _, line := range strings.Fields(apps) {
		ref, rest, _ := strings.Cut(line, "=")
		state, version, _ := strings.Cut(rest, "@")
		if state != "deployed" {
			pending = append(pending, line)
			continue
		}
		if ref == turtles && wantTurtles != "" {
			turtlesOK = version == wantTurtles
			if !turtlesOK {
				pending = append(pending, line+" (want "+wantTurtles+")")
			}
		}
	}
	if !turtlesOK && !strings.Contains(apps, turtles+"=") {
		pending = append(pending, turtles+" missing (want "+wantTurtles+")")
	}

	return pending
}

// unreadyCattleDeployments returns the "ns/name=ready/replicas" lines of cattle-* deployments not fully ready.
func unreadyCattleDeployments(out string) []string {
	var pending []string
	for _, line := range strings.Fields(out) {
		ref, counts, _ := strings.Cut(line, "=")
		ready, replicas, _ := strings.Cut(counts, "/")
		if strings.HasPrefix(ref, "cattle-") && replicas != "0" && ready != replicas {
			pending = append(pending, line)
		}
	}

	return pending
}

// webhookRolledOut parses "observedGen/gen updated/ready/replicas" and reports a finished rollout.
func webhookRolledOut(status string) bool {
	var observed, gen, updated, ready, replicas int
	if _, err := fmt.Sscanf(status, "%d/%d %d/%d/%d", &observed, &gen, &updated, &ready, &replicas); err != nil {
		return false
	}

	return replicas > 0 && observed >= gen && updated == replicas && ready == replicas
}

func setRancherSetting(name, value string) {
	patch, err := json.Marshal(map[string]string{"value": value})
	Expect(err).NotTo(HaveOccurred())
	args := []string{"patch", "settings.management.cattle.io", name, "--type=merge", "-p", string(patch)}
	out, err := rancherKubectl(args...)
	logCommand("Set rancher setting "+name, kubectlLine(args...), out, err)
	Expect(err).NotTo(HaveOccurred(), "set rancher setting %s", name)
}

// redactErr masks the registration token in a command error before it is logged.
func redactErr(t *rancher.RegistrationToken, err error) error {
	if err == nil {
		return nil
	}

	return errors.New(t.Redact(err.Error()))
}

func orNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}

	return strings.Join(items, ", ")
}

// downstreamKubectl is a server node's own kubectl; sudo's secure_path may lack the product bin dirs.
func downstreamKubectl(product string) string {
	return fmt.Sprintf("sudo env PATH=/usr/local/bin:/opt/bin:/var/lib/rancher/%[1]s/bin:/usr/bin:/bin "+
		"kubectl --kubeconfig /etc/rancher/%[1]s/%[1]s.yaml", product)
}

// standaloneInstallCmd installs a server or agent that reads config.yaml; version is validated by rancher.ValidateVersion.
func standaloneInstallCmd(product, version, kind string) string {
	if product == "rke2" {
		return "curl -sfL https://get.rke2.io | sudo INSTALL_RKE2_VERSION='" + version + "' INSTALL_RKE2_TYPE='" + kind +
			"' sh - && sudo systemctl enable --now rke2-" + kind
	}

	return "curl -sfL https://get.k3s.io | sudo INSTALL_K3S_VERSION='" + version + "' INSTALL_K3S_EXEC='" + kind + "' sh -"
}
