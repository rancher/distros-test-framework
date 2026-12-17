package testcase

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/aws"
	"github.com/rancher/distros-test-framework/internal/pkg/qase"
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
	Product        string
	Version        string   // INSTALL_VERSION: the host cluster Rancher is deployed on, once
	Targets        []Target // versions the provision and import workflows run on, all at once
	DataURL        string
	KDMSource      string // the KDM_SOURCE input: a PR or data.json URL
	KDMBranch      string // the KDM PR's base branch, already checked against the Rancher line; "" for a URL
	ResourceName   string
	ProvisionNodes [][]string // roles per custom cluster node, from rancher.ParseLayout
	ImportNodes    [][]string // roles per imported cluster node; servers first
	// RunProvision and RunImport select the provision and import+upgrade workflows; RunSnapshot adds the
	// etcd snapshot/restore of the provisioned cluster.
	RunProvision, RunImport, RunSnapshot bool
	// RunReboot selects the host cluster reboot check.
	RunReboot bool
	// ImportServerFlags and ImportWorkerFlags are extra config.yaml settings for the rke2 standalone nodes.
	ImportServerFlags, ImportWorkerFlags map[string]any
	ImportOptionalFiles                  []rancher.OptionalFile // fetched on standalone servers before rke2 starts
	// ForcePasswordChange makes Rancher ask for a new admin password at the next UI login after the run.
	ForcePasswordChange bool
	// ProvisionType is ProvisionTypeCustom or ProvisionTypeNodeDriver; RunID tags the node-driver instances.
	ProvisionType, RunID string
}

// RancherDay1 carries state between the ordered Rancher day-1 specs.
type RancherDay1 struct {
	RancherDay1Config
	cluster      *driver.Cluster
	artifactsDir string
	baseURL      string

	api            *rancher.Client
	browser        *ui.Browser
	awsClient      *aws.Client
	adminUser      string
	adminPassword  string
	rancherVersion string // server-version setting, for the KDM issue comment

	targets   []*day1Target
	nodeIPs   map[string]string // node name -> public IP, for debug collection
	debugRuns int

	machineConfig rancher.EC2MachineConfig // node-driver machine settings, from TFVARS
	kubeconfigDir string                   // node-driver clusters' kubeconfigs, removed at cleanup

	// The first spec of each step starts it for every version; later versions' specs only wait.
	provisionOnce, snapshotOnce, restoreOnce, importOnce, upgradeOnce sync.Once
}

// NewRancherDay1 prepares the day-1 flow; versions must already be validated against data.json.
func NewRancherDay1(cluster *driver.Cluster, cfg *RancherDay1Config) *RancherDay1 {
	return &RancherDay1{
		RancherDay1Config: *cfg,
		cluster:           cluster,
		artifactsDir:      filepath.Join(resources.BasePath(), "artifacts", "rancherday1"),
		baseURL:           "https://" + cluster.FQDN,
		nodeIPs:           map[string]string{},
		targets:           newTargets(cfg),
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
		r.rancherVersion = v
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
	stuck := waitRancherIdle("before the host reboot", rebootQuiet, "30m", true, nil)
	downstream := r.readyDownstream("before the host reboot")
	// Record every cluster's final state before the reboot changes anything, to compare with the one after.
	r.shootClustersActive(downstream, "before the host reboot", 0, PreRebootShot)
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
	waitRancherIdle("after the host reboot", 0, "15m", false, stuck)
	waitDownstreamReady(downstream, "after the host reboot")
	Eventually(func() error {
		_, err := r.api.ChannelReleases(context.Background(), r.Product)
		return err
	}, "10m", "15s").Should(Succeed(), "rancher API not answering after the host reboot")
	// Restarted controllers can show Active and only then Unavailable until the agents reconnect (archive 28).
	r.shootClustersActive(downstream, "after the host reboot", activeHold, "rancher-after-host-reboot")
}

// waitClustersActive waits until the cluster list would show local and each of clusters (name -> id) as a
// plain Active, the state the screenshot is meant to record.
// activeHold is how long the clusters must stay Active after the reboot before the cluster list is shot.
const activeHold = 3 * time.Minute

// activeShotTries bounds the retakes of a screenshot during which a cluster left Active.
const activeShotTries = 3

// shootClustersActive screenshots the cluster list between two checks that local and clusters show Active,
// so a shot taken while a state changes is retaken instead of recorded.
func (r *RancherDay1) shootClustersActive(clusters map[string]string, when string, hold time.Duration, name string) {
	names := clusterNames(clusters)
	for attempt := 1; ; attempt++ {
		r.waitClustersActive(names, when, hold)
		Expect(r.browser.Open(clusterListPath, "local", 3*time.Minute)).To(Succeed())
		shot, err := r.browser.Screenshot(name)
		Expect(err).NotTo(HaveOccurred())
		states, err := r.api.ProvisioningClusterStates(context.Background())
		Expect(err).NotTo(HaveOccurred(), "read the cluster states after the screenshot %s", when)
		pending := rancher.NotActive(states, names)
		if len(pending) == 0 {
			recordScreenshot(shot)
			resources.LogLevel("info", "Screenshot: %s", shot)

			return
		}
		Expect(os.Remove(shot)).To(Succeed())
		Expect(attempt).To(BeNumerically("<", activeShotTries),
			"clusters kept leaving Active %s, during %d screenshots: %s", when, attempt, strings.Join(pending, "; "))
		resources.LogLevel("warn", "Clusters left Active during the screenshot %s, retaking it: %s", when,
			strings.Join(pending, "; "))
	}
}

func clusterNames(clusters map[string]string) []string {
	names := make([]string, 0, len(clusters))
	for name := range clusters {
		names = append(names, name)
	}
	sort.Strings(names)

	return append([]string{"local"}, names...)
}

// waitClustersActive waits until every named cluster has shown Active at consecutive polls for hold.
func (r *RancherDay1) waitClustersActive(names []string, when string, hold time.Duration) {
	var last string
	var since time.Time
	Eventually(func(g Gomega) {
		states, err := r.api.ProvisioningClusterStates(context.Background())
		g.Expect(err).NotTo(HaveOccurred())
		pending := rancher.NotActive(states, names)
		logChange(&last, "Waiting for the clusters to show Active "+when, strings.Join(pending, "; "))
		g.Expect(activeHeld(pending, &since, time.Now(), hold)).To(Succeed())
	}, "15m", "15s").Should(Succeed(), "clusters not Active in the cluster list %s", when)
	resources.LogLevel("info", "Clusters Active %s for %s: %s", when, hold, strings.Join(names, ", "))
}

// activeHeld returns nil once no cluster has been pending for hold; any pending cluster restarts the hold.
func activeHeld(pending []string, since *time.Time, now time.Time, hold time.Duration) error {
	if len(pending) > 0 {
		heldFor(since, false, now)
		return fmt.Errorf("not Active: %s", strings.Join(pending, "; "))
	}
	if held := heldFor(since, true, now); held < hold {
		return fmt.Errorf("Active for %s of %s", held.Round(time.Second), hold)
	}

	return nil
}

// PreRebootShot names the cluster list screenshot taken just before the host reboot.
const PreRebootShot = "final-cluster-list-before-reboot"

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

	var offered, want []string
	for _, t := range r.targets {
		want = append(want, t.Version)
	}
	Eventually(func(g Gomega) {
		offered, err = r.api.ChannelReleases(context.Background(), r.Product)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(offered).To(ContainElements(want))
	}, "10m", "15s").Should(Succeed(),
		"rancher never offered %v from %s; check minChannelServerVersion/maxChannelServerVersion",
		want, r.DataURL)
	resources.LogLevel("info", "Rancher offers %s versions: %v", r.Product, offered)
}

// CheckKDMSource records that the KDM PR targets this Rancher line's branch and lists both versions;
// both were checked before any infrastructure was created.
func (r *RancherDay1) CheckKDMSource() {
	if r.KDMBranch == "" {
		Skip("KDM_SOURCE is a data.json URL, not a PR, so there is no target branch to check")
	}
	var versions []string
	for _, t := range r.targets {
		versions = append(versions, t.Version)
		if t.PreviousVersion != "" {
			versions = append(versions, t.PreviousVersion)
		}
	}
	resources.LogLevel("info", "KDM PR %s targets %s, the branch this Rancher line reads; its data.json %s lists %s",
		r.KDMSource, r.KDMBranch, r.DataURL, strings.Join(versions, ", "))
}

// cisHostPrep is the rke2 CIS host setup from the hardening guide, as the qa-infra playbook applies it.
const cisHostPrep = `sudo sh -c 'getent passwd etcd >/dev/null || useradd -r -c "etcd user" -s /sbin/nologin -M etcd -U
printf "%s\n" vm.panic_on_oom=0 vm.overcommit_memory=1 kernel.panic=10 kernel.panic_on_oops=1 \
  kernel.keys.root_maxbytes=25000000 > /etc/sysctl.d/60-rke2-cis.conf && systemctl restart systemd-sysctl'`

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
	for name, args := range rancherDebugObjects {
		out, kerr := rancherKubectl(args...)
		save(name, out, kerr)
	}

	r.saveNodeDebug(save)
	r.saveBrowserDebug(spec)

	lines := strings.Split(strings.TrimSpace(rancherLogs), "\n")
	resources.LogLevel("info", "Debug data for %q saved to %s; last rancher log lines:\n%s",
		spec, dir, strings.Join(lines[max(0, len(lines)-40):], "\n"))
}

// rancherDebugObjects are the Rancher host cluster objects and logs CollectDebug saves, by file name.
var rancherDebugObjects = map[string][]string{
	"provisioning-clusters.yaml": {"get", "clusters.provisioning.cattle.io", "-n", rancher.FleetNamespace, "-o", "yaml"},
	"management-clusters.yaml":   {"get", "clusters.management.cattle.io", "-o", "yaml"},
	"rkecontrolplanes.yaml":      {"get", "rkecontrolplanes.rke.cattle.io", "-n", rancher.FleetNamespace, "-o", "yaml"},
	"machines.txt":               {"get", "machines.cluster.x-k8s.io", "-n", rancher.FleetNamespace, "-o", "wide"},
	"etcdsnapshots.txt":          {"get", "etcdsnapshots.rke.cattle.io", "-n", rancher.FleetNamespace},
	"events.txt":                 {"get", "events", "-n", rancher.FleetNamespace, "--sort-by=.lastTimestamp"},
	"cattle-system-pods.txt":     {"get", "pods", "-n", "cattle-system", "-o", "wide"},
	"machines.yaml":              {"get", "machines.cluster.x-k8s.io", "-n", rancher.FleetNamespace, "-o", "yaml"},
	"local-nodes.txt":            {"get", "nodes", "-o", "wide"},
	// The system charts' repo: a failed download shows in its conditions, not in Rancher's log tail.
	"clusterrepos.yaml": {"get", "clusterrepos.catalog.cattle.io", "-o", "yaml"},
	// Node-driver machines: the EC2 driver's view and its provisioning job pods.
	"amazonec2machines.yaml": {
		"get", "amazonec2machines.rke-machine.cattle.io", "-n", rancher.FleetNamespace, "-o", "yaml",
	},
	"fleet-default-pods.txt": {"get", "pods", "-n", rancher.FleetNamespace, "-o", "wide"},
	"local-pods.txt":         {"get", "pods", "-A", "-o", "wide"},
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

	downstream := map[string][]string{
		"cluster-agent.log": {"logs", "-n", "cattle-system", "-l", "app=cattle-cluster-agent", "--tail=300"},
		"nodes.txt":         {"get", "nodes", "-o", "wide"},
		"pods.txt":          {"get", "pods", "-A", "-o", "wide"},
		// Rancher upgrades imported clusters with system-upgrade-controller plans.
		"upgrade-plans.yaml": {"get", "plans.upgrade.cattle.io", "-A", "-o", "yaml"},
		"upgrade-jobs.txt":   {"get", "jobs", "-n", "cattle-system", "-o", "wide"},
		"upgrade-pods.txt":   {"describe", "pods", "-n", "cattle-system", "-l", "upgrade.cattle.io/plan"},
		"suc.log":            {"logs", "-n", "cattle-system", "deploy/system-upgrade-controller", "--tail=300"},
		// The downstream rancher-webhook fails closed; its scheduling events explain a stuck restore.
		"webhook-pods.txt": {"describe", "pods", "-n", "cattle-system", "-l", "app=rancher-webhook"},
	}
	clusters := map[string]*kube{}
	for _, t := range r.targets {
		clusters[debugLabel(t.custom)], clusters[debugLabel(t.imported)] = t.customKube, t.importKube
	}
	for label, k := range clusters {
		if k == nil {
			continue
		}
		for file, args := range downstream {
			out, err := k.kubectl(time.Minute, args...)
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
		AddReportEntry(qase.FailureScreenshotEntry, path, ReportEntryVisibilityNever)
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

	r.trackTaggedInstances()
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
	if r.ProvisionType == ProvisionTypeNodeDriver {
		ids = r.cleanupNodeDriver()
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

func (r *RancherDay1) checkDropdown(path, selector, label, want string) {
	r.checkDropdownRetry(path, selector, label, want, nil)
}

// dropdownTries bounds the reloads for a dropdown read that hit a dashboard loading race.
const dropdownTries = 3

// checkDropdownRetry is checkDropdown, but when stale(options) is true the page loaded wrong data, so it
// reloads and reads again, up to dropdownTries times; the screenshot and the assertion use the last read.
func (r *RancherDay1) checkDropdownRetry(path, selector, label, want string, stale func([]string) string) {
	var options []string
	for attempt := 1; ; attempt++ {
		Expect(r.browser.Open(path, "Kubernetes Version", 3*time.Minute)).To(Succeed())
		var err error
		options, err = r.browser.DropdownOptions(selector, want, time.Minute)
		Expect(err).NotTo(HaveOccurred())
		why := ""
		if stale != nil {
			why = stale(options)
		}
		if why == "" || attempt == dropdownTries {
			break
		}
		resources.LogLevel("warn", "%s dropdown, try %d of %d: %s; reloading. Options: %v",
			label, attempt, dropdownTries, why, options)
		Expect(r.browser.CloseDropdown(10 * time.Second)).To(Succeed())
	}
	shot, err := r.browser.Screenshot(label + "-dropdown-" + want)
	Expect(err).NotTo(HaveOccurred())
	recordScreenshot(shot)
	resources.LogLevel("info", "%s dropdown (%s): %v", label, shot, options)
	// Reopening the same #basic URL doesn't reload, so a menu left open covers the next field.
	Expect(r.browser.CloseDropdown(10 * time.Second)).To(Succeed())
	Expect(options).To(ContainElement(ContainSubstring(want)), "%s dropdown is missing %s", label, want)
}

func (r *RancherDay1) openAndShoot(path, waitText, name string) {
	Expect(r.browser.Open(path, waitText, 3*time.Minute)).To(Succeed())
	shot, err := r.browser.Screenshot(name)
	Expect(err).NotTo(HaveOccurred())
	recordScreenshot(shot)
	resources.LogLevel("info", "Screenshot: %s", shot)
}

// recordScreenshot ties the evidence screenshot to the running spec, for Qase and kdm-evidence.md.
func recordScreenshot(path string) {
	AddReportEntry(qase.ScreenshotEntry, path, ReportEntryVisibilityNever)
}

func createRancherCluster(name, version, cni string) string {
	manifest, err := rancher.ClusterManifest(name, version, cni)
	Expect(err).NotTo(HaveOccurred())
	applyRancherManifest(name, manifest)

	return waitManagementCluster(name)
}

// applyRancherManifest applies one object to the Rancher host cluster.
func applyRancherManifest(name, manifest string) {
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
		logCommand(fmt.Sprintf("Create rancher object %s (attempt %d)", name, attempt),
			"kubectl apply -f - <<EOF\n"+manifest+"\nEOF", out, applyErr)

		return applyErr
	}, "5m", "10s").Should(Succeed(), "create rancher object %s", name)
}

// waitManagementCluster returns the management cluster ID Rancher assigns to provisioning cluster name.
func waitManagementCluster(name string) string {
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

func waitClusterVersion(name, id string, k *kube, version string, nodes int, timeout string) {
	var last string
	var pullSince time.Time
	what := fmt.Sprintf("Waiting for %s on %s (%d nodes)", name, version, nodes)
	Eventually(func(g Gomega) {
		pulls := upgradeImagePullFailures(k)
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
		kubelets, nodeErr := k.kubectl(time.Minute, "get", "nodes", "-o", "jsonpath="+
			"{range .items[*]}{.metadata.name}={.status.nodeInfo.kubeletVersion}="+
			`{.status.conditions[?(@.type=="Ready")].status} {end}`)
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
func upgradeImagePullFailures(k *kube) []string {
	out, err := k.kubectl(time.Minute, "get", "pods", "-n", "cattle-system", "-l", "upgrade.cattle.io/plan", "-o", "json")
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

// systemAgentErrors returns the instructions the rancher-system-agent of the nodes named prefix* failed
// to run in the last hour, e.g. `exec: "k3s": executable file not found in $PATH`.
func (r *RancherDay1) systemAgentErrors(prefix string) string {
	var lines []string
	reached := false
	for name, ip := range r.nodeIPs {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		reached = true
		out, err := onNode(ip, `sudo journalctl -u rancher-system-agent --since "-1h" --no-pager |`+
			` grep -E "error executing instruction|level=error" | tail -n 5`, time.Minute)
		if err != nil {
			lines = append(lines, fmt.Sprintf("%s (%s): could not read journal: %v", name, ip, err))
		} else if out = strings.TrimSpace(out); out != "" {
			lines = append(lines, fmt.Sprintf("%s (%s):\n%s", name, ip, out))
		}
	}
	if !reached {
		return "not collected: no SSH access to these nodes (node driver)"
	}
	if len(lines) == 0 {
		return "none found"
	}
	sort.Strings(lines)

	return strings.Join(lines, "\n")
}

// checkCNI checks an rke2 cluster deploys exactly the CNI it was created with, through rke2's HelmCharts.
func (r *RancherDay1) checkCNI(name string, k *kube, cni string) {
	if r.Product != "rke2" {
		return
	}
	var charts string
	Eventually(func() error {
		out, err := k.kubectl(time.Minute, "get", "helmcharts.helm.cattle.io", "-n", "kube-system",
			"-o", "jsonpath={.items[*].metadata.name}")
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

// bumpGeneration sets the cluster's spec.rkeConfig.<field> to body (holding one %d) with the next generation
// and returns it.
func bumpGeneration(cluster, field, body string) int {
	raw, err := rancherKubectl("get", "clusters.provisioning.cattle.io", "-n", rancher.FleetNamespace, cluster,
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
		"patch", "clusters.provisioning.cattle.io", "-n", rancher.FleetNamespace, cluster,
		"--type=merge", "-p", patch,
	}
	out, err := rancherKubectl(args...)
	logCommand(fmt.Sprintf("Request %s generation %d on %s", field, gen, cluster), kubectlLine(args...), out, err)
	Expect(err).NotTo(HaveOccurred(), "request %s generation %d", field, gen)

	return gen
}

// waitControlPlane waits until done; once failed is true Rancher has given up on the request,
// so it stops at once and reports what the custom nodes' system agents logged.
func (r *RancherDay1) waitControlPlane(t *day1Target, what, timeout string, done, failed func(*rancher.ControlPlane) bool) {
	var last, phases string
	var phaseSince time.Time
	Eventually(func(g Gomega) {
		raw, err := rancherKubectl("get", "rkecontrolplanes.rke.cattle.io", "-n", rancher.FleetNamespace,
			t.custom, "-o", "json")
		g.Expect(err).NotTo(HaveOccurred())
		cp, err := rancher.ParseControlPlane(raw)
		g.Expect(err).NotTo(HaveOccurred())
		logChange(&last, "Waiting for "+what+" on "+t.custom, fmt.Sprintf("create=%s restore=%s ready=%v",
			cp.Status.ETCDSnapshotCreatePhase, cp.Status.ETCDSnapshotRestorePhase, cp.Ready()))
		if failed(cp) {
			StopTrying(fmt.Sprintf("rancher reports %s Failed on %s; rancher-system-agent errors:\n%s",
				what, t.custom, r.systemAgentErrors(t.custom+"-"))).Now()
		}
		if now := fmt.Sprintf("create=%s restore=%s", cp.Status.ETCDSnapshotCreatePhase,
			cp.Status.ETCDSnapshotRestorePhase); now != phases {
			phases, phaseSince = now, time.Time{}
		}
		if heldFor(&phaseSince, !done(cp), time.Now()) > phaseStall {
			StopTrying(fmt.Sprintf("%s on %s stuck at %s for %s; rancher: %q; downstream rancher-webhook pods:\n%s",
				what, t.custom, phases, phaseStall, cp.ReadyMessage(), webhookPods(t.customKube))).Now()
		}
		g.Expect(done(cp)).To(BeTrue(), "%s not finished: create=%s restore=%s ready=%v", what,
			cp.Status.ETCDSnapshotCreatePhase, cp.Status.ETCDSnapshotRestorePhase, cp.Ready())
	}, timeout, "20s").Should(Succeed(), "%s on %s", what, t.custom)
}

// phaseStall bounds one snapshot/restore phase; each normally takes minutes. A restore whose only worker is
// stopped can wait forever for the cluster agent (k3s, archive 23), behind the fail-closed downstream webhook.
const phaseStall = 15 * time.Minute

// webhookPods shows where a downstream cluster's rancher-webhook runs, since it fails closed when it can't.
func webhookPods(k *kube) string {
	out, err := k.kubectl(time.Minute, "get", "pods", "-n", "cattle-system", "-l", "app=rancher-webhook", "-o", "wide")
	if err != nil {
		return "unavailable: " + err.Error()
	}

	return out
}

func listSnapshots(cluster string) string {
	raw, err := rancherKubectl("get", "etcdsnapshots.rke.cattle.io", "-n", rancher.FleetNamespace,
		"-l", "rke.cattle.io/cluster-name="+cluster, "-o", "json")
	Expect(err).NotTo(HaveOccurred(), "list etcd snapshots")

	return raw
}

func onNode(ip, cmd string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	return resources.RunCommandOnNodeContext(ctx, cmd, ip)
}

// CheckReleaseArtifacts runs release_checks.sh for version before any infrastructure is created. It checks
// the GitHub assets, Docker Hub images and Prime registry: PRIME_RC_REGISTRY for an RC, registry.rancher.com for GA.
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
func waitRancherWebhook() {
	var unindexed, lastRefresh time.Time
	waitDeployment("rancher-webhook", "10m", func() {
		index, err := rancherKubectl("get", "clusterrepos.catalog.cattle.io", rancherChartsRepo,
			"-o", "jsonpath={.status.indexConfigMapName}")
		now := time.Now()
		if chartRepoRefreshDue(heldFor(&unindexed, err == nil && index == "", now), lastRefresh, now) {
			refreshChartRepo(now)
			lastRefresh = now
		}
	})
}

// rancherChartsRepo holds Rancher's system charts (webhook, fleet, turtles); nothing installs without its index.
const rancherChartsRepo = "rancher-charts"

// chartRepoStall: a failed first download leaves the repo unindexed, and Rancher retries it only after an
// hour (archive 27), so the wait refreshes it like the UI's Refresh, at most once per stall.
const chartRepoStall = 3 * time.Minute

func chartRepoRefreshDue(unindexedFor time.Duration, lastRefresh, now time.Time) bool {
	return unindexedFor >= chartRepoStall && now.Sub(lastRefresh) >= chartRepoStall
}

func refreshChartRepo(now time.Time) {
	conditions, _ := rancherKubectl("get", "clusterrepos.catalog.cattle.io", rancherChartsRepo,
		"-o", "jsonpath={.status.conditions}")
	resources.LogLevel("warn", "ClusterRepo %s has no chart index after %s, so rancher-webhook can't install; "+
		"refreshing it. Conditions: %s", rancherChartsRepo, chartRepoStall, conditions)
	args := []string{
		"patch", "clusterrepos.catalog.cattle.io", rancherChartsRepo, "--type=merge",
		"-p", fmt.Sprintf(`{"spec":{"forceUpdate":%q}}`, now.UTC().Format(time.RFC3339)),
	}
	out, err := rancherKubectl(args...)
	logCommand("Refresh ClusterRepo "+rancherChartsRepo, kubectlLine(args...), out, err)
}

// waitDeployment waits until a cattle-system deployment has rolled out with every replica ready;
// whileWaiting runs at each poll before the check.
func waitDeployment(name, timeout string, whileWaiting ...func()) {
	Eventually(func(g Gomega) {
		for _, f := range whileWaiting {
			f()
		}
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
// CAPI for) and no helm-operation pod runs, continuously for quiet. Releases in known are ignored; with
// tolerateStuck, releases stuck past the grace join them, and the result lists them all.
func waitRancherIdle(when string, quiet time.Duration, timeout string, tolerateStuck bool, known []string) []string {
	var last string
	var idleSince time.Time
	stuck := stuckTracker{known: known, tolerate: tolerateStuck}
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
		now := time.Now()
		running := runningHelmOperations(pods)
		unsettled, fatal := stuck.observe(unsettledApps(apps, turtlesVersion(feature, want)), running, now, when)
		if len(fatal) > 0 {
			StopTrying(fmt.Sprintf("rancher charts stuck %s with no helm-operation running; Rancher does not retry a "+
				"pending-* release (pkg/catalogv2/system): %s", when, strings.Join(fatal, " "))).Now()
		}
		busy := append(append([]string{}, unsettled...), running...)
		logChange(&last, "Waiting for Rancher's charts to be idle "+when, strings.Join(busy, " "))
		idle := heldFor(&idleSince, len(busy) == 0, now)
		g.Expect(busy).To(BeEmpty())
		g.Expect(idle).To(BeNumerically(">=", quiet), "charts idle for less than %s", quiet)
	}, timeout, "15s").Should(Succeed(), "rancher charts not idle %s", when)

	return stuck.known
}

// stuckTracker handles releases stuck pending-* with no helm-operation running. Rancher never retries them, so
// one left by Rancher's own start (archive 29: fleet, after a rancher pod restart) can't settle before the
// reboot and can't be blamed on it after; any other release stuck after the reboot is fatal.
type stuckTracker struct {
	known    []string
	tolerate bool
	since    time.Time
}

// observe returns unsettled without the known stuck releases, and the stuck ones to fail on.
func (s *stuckTracker) observe(unsettled, running []string, now time.Time, when string) (rest, fatal []string) {
	for _, app := range unsettled {
		if !slices.Contains(s.known, app) {
			rest = append(rest, app)
		}
	}
	stuck := stuckReleases(rest, running)
	if heldFor(&s.since, len(stuck) > 0, now) <= stuckReleaseGrace {
		return rest, nil
	}
	if !s.tolerate {
		return rest, stuck
	}
	resources.LogLevel("warn", "Rancher finding: charts stuck %s with no helm-operation running, which Rancher "+
		"never retries; the reboot check ignores them: %s", when, strings.Join(stuck, " "))
	s.known, s.since = append(s.known, stuck...), time.Time{}

	return slices.DeleteFunc(rest, func(app string) bool { return slices.Contains(stuck, app) }), nil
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
	for _, t := range r.targets {
		if t.customReady {
			ids[t.custom] = t.customID
		}
		if t.importReady {
			ids[t.imported] = t.importID
		}
	}
	for name, id := range ids {
		var status string
		Eventually(func() (err error) { status, err = clusterReady(id); return err }, "2m", "5s").
			Should(Succeed(), "read %s Ready in rancher %s", name, when)
		if status != "True" {
			resources.LogLevel("warn", "%s is not Ready in rancher %s (Ready=%q); not checked after it", name, when, status)
			delete(ids, name)
		}
	}

	return ids
}

// clusterReady is a variable so tests can simulate a failing kubectl.
var clusterReady = func(id string) (string, error) {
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
