package testcase

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/aws"
	"github.com/rancher/distros-test-framework/internal/pkg/rancher"
	"github.com/rancher/distros-test-framework/internal/resources"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Target is one Kubernetes version the provision (+ snapshot/restore) and import/upgrade workflows run on.
type Target struct {
	Version         string // custom cluster version and imported upgrade target
	PreviousVersion string // released version the imported cluster starts on; "" without the import workflow
	ProvisionCNI    string // rke2 cni the custom cluster must run, resolved against this version's KDM entry
	ImportCNI       string // rke2 cni the standalone cluster must run, resolved against the previous release
}

// day1Target carries one version's clusters between the ordered specs. The first spec of each step starts
// that step for every version, and a version that fails to start fails only its own spec.
type day1Target struct {
	Target
	custom, imported string // Rancher cluster names

	customID    string
	customKube  *kube
	customErr   error
	customReady bool

	snapGen                int
	snapBefore             map[string]bool
	snapErr                error
	snapshot, snapshotFile string

	restoreGen int
	restoreErr error

	importID, importKubectlIP string
	importKube                *kube
	importErr                 error
	importReady               bool

	upgradeErr error
}

var minorPattern = regexp.MustCompile(`^v(\d+)\.(\d+)\.`)

// ClusterSuffix names a version's day-1 clusters by its Kubernetes minor, e.g. v1.37.3+k3s1 -> "1-37".
func ClusterSuffix(version string) string {
	m := minorPattern.FindStringSubmatch(version)
	if m == nil {
		return ""
	}

	return m[1] + "-" + m[2]
}

// ParseTargets builds the version matrix from the comma-separated VERSIONS, K8S_PREVIOUS_VERSIONS and
// QASE_RUN_IDS, matched by position. VERSIONS may leave out INSTALL_VERSION: a new minor is tested on a
// host still on the previous one; K8S_PREVIOUS_VERSIONS is needed with the import workflow; no run IDs means no Qase.
func ParseTargets(versions, previous, runIDs string, withImport bool) (targets []Target, qaseRuns []int64, err error) {
	vs, ps, rs := splitList(versions), splitList(previous), splitList(runIDs)
	if len(vs) == 0 {
		return nil, nil, errors.New("VERSIONS needs at least one version, e.g. INSTALL_VERSION")
	}
	if withImport && len(ps) != len(vs) {
		return nil, nil, fmt.Errorf("K8S_PREVIOUS_VERSIONS has %d entries for %d VERSIONS; give one previous release "+
			"per version when RUN_IMPORT=true", len(ps), len(vs))
	}
	if len(rs) > 0 && len(rs) != len(vs) {
		return nil, nil, fmt.Errorf("QASE_RUN_IDS has %d entries for %d VERSIONS", len(rs), len(vs))
	}

	suffixes := map[string]string{}
	for i, v := range vs {
		suffix := ClusterSuffix(v)
		if suffix == "" {
			return nil, nil, fmt.Errorf("VERSIONS entry %q is not a v<major>.<minor>.<patch> version", v)
		}
		// Cluster names carry the minor, and each Kubernetes branch is one entry of the matrix.
		if other, dup := suffixes[suffix]; dup {
			return nil, nil, fmt.Errorf("VERSIONS lists two %s versions (%s, %s); give one per minor", suffix, other, v)
		}
		suffixes[suffix] = v
		t := Target{Version: v}
		if withImport {
			t.PreviousVersion = ps[i]
		}
		targets = append(targets, t)
	}
	for _, raw := range rs {
		id, perr := strconv.ParseInt(raw, 10, 32)
		if perr != nil || id <= 0 {
			return nil, nil, fmt.Errorf("QASE_RUN_IDS entry %q is not a run number", raw)
		}
		qaseRuns = append(qaseRuns, id)
	}

	return targets, qaseRuns, nil
}

// HostTarget is the index of the target on hostVersion (INSTALL_VERSION), else 0: a new minor is tested on a
// host still on the previous minor, and the one-time results then go with the first version.
func HostTarget(targets []Target, hostVersion string) int {
	return max(0, slices.IndexFunc(targets, func(t Target) bool { return t.Version == hostVersion }))
}

func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}

	return out
}

// newTargets keeps today's cluster names for a single version and adds the minor when there are several.
// Node-driver clusters carry the job's prefix and version, since their EC2 instances are named after them.
func newTargets(cfg *RancherDay1Config) []*day1Target {
	targets := cfg.Targets
	out := make([]*day1Target, len(targets))
	for i, t := range targets {
		custom, imported := day1CustomCluster, day1ImportCluster
		if len(targets) > 1 {
			custom += "-" + ClusterSuffix(t.Version)
			imported += "-" + ClusterSuffix(t.Version)
		}
		if cfg.ProvisionType == ProvisionTypeNodeDriver {
			custom = nodeDriverClusterName(cfg.ResourceName, t.Version, cfg.Product)
		}
		out[i] = &day1Target{Target: t, custom: custom, imported: imported}
	}

	return out
}

// debugLabel prefixes a downstream cluster's debug files, e.g. "custom" or "import-1-36".
func debugLabel(clusterName string) string { return strings.TrimPrefix(clusterName, "day1-") }

// CheckCreateDropdown screenshots the create-cluster version dropdown with version i highlighted;
// on rke2 it does the same for the Container Network dropdown and that version's CNI.
func (r *RancherDay1) CheckCreateDropdown(i int) {
	r.requireProvisionRun()
	t := r.targets[i]
	createPath := clusterListPath + "/create?type=custom#basic"
	r.checkDropdown(createPath, provisionSelect, "create", t.Version)
	if r.Product == "rke2" {
		r.checkDropdown(createPath, cniSelect, "create-cni-"+t.Version, t.ProvisionCNI)
	}
}

// ProvisionCustom waits for version i's custom cluster; the first call starts every version's cluster.
func (r *RancherDay1) ProvisionCustom(i int) {
	r.requireProvisionRun()
	r.provisionOnce.Do(r.startProvisioning)
	// Rancher may still create node-driver machines after a failure, so track them either way.
	defer r.trackTaggedInstances()
	t := r.targets[i]
	Expect(t.customErr).NotTo(HaveOccurred(), "start %s on %s", t.custom, t.Version)

	waitClusterVersion(t.custom, t.customID, t.customKube, t.Version, len(r.ProvisionNodes), "40m")
	t.customReady = true
	r.logNodeConfigs(t.custom + "-")
	r.checkCNI(t.custom, t.customKube, t.ProvisionCNI)
	r.openAndShoot(clusterListPath, t.custom, "custom-provisioned-"+t.Version)
}

// startProvisioning creates every version's custom cluster, launches all their nodes at once and
// registers them in parallel; Rancher then provisions the clusters side by side.
func (r *RancherDay1) startProvisioning() {
	if r.ProvisionType == ProvisionTypeNodeDriver {
		r.startNodeDriverProvisioning()
		return
	}
	tokens := map[*day1Target]*rancher.RegistrationToken{}
	for _, t := range r.targets {
		t.customErr = InterceptGomegaFailure(func() {
			resources.LogLevel("debug", "Provision cluster %s cni %q", t.custom, t.ProvisionCNI)
			t.customID = createRancherCluster(t.custom, t.Version, t.ProvisionCNI)
			tokens[t] = r.registrationToken(t.customID, "node command",
				func(tk *rancher.RegistrationToken) string { return tk.InsecureNodeCommand })
		})
	}

	var names []string
	owner, roles := map[string]*day1Target{}, map[string][]string{}
	for _, t := range r.targets {
		if t.customErr != nil {
			continue
		}
		for i, rl := range r.ProvisionNodes {
			name := fmt.Sprintf("%s-%d-%s", t.custom, i+1, strings.Join(rl, "-"))
			names, owner[name], roles[name] = append(names, name), t, rl
		}
	}
	nodes := r.launchNodesFor(names, owner, func(t *day1Target, err error) { t.customErr = err })
	registerCustomNodes(r.Product, names, owner, roles, nodes, tokens)
}

// registerCustomNodes runs every node's registration command at once, then logs them in order and records
// each version's first failure and its kubectl node.
func registerCustomNodes(product string, names []string, owner map[string]*day1Target, roles map[string][]string,
	nodes map[string]downstreamNode, tokens map[*day1Target]*rancher.RegistrationToken,
) {
	type registration struct {
		name, cmd, out string
		err            error
	}
	results := make([]registration, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		t := owner[name]
		if t.customErr != nil {
			continue
		}
		results[i] = registration{name: name, cmd: tokens[t].InsecureNodeCommand + " --" + strings.Join(roles[name], " --")}
		wg.Add(1)
		go func(i int, ip string) {
			defer wg.Done()
			results[i].out, results[i].err = onNodeStdin(ip, results[i].cmd, registerTimeout)
		}(i, nodes[name].public)
	}
	wg.Wait()

	for i, name := range names {
		t, res := owner[name], results[i]
		if res.name == "" {
			continue
		}
		token, ip := tokens[t], nodes[name].public
		resources.LogLevel("info", "Custom %s node %s (%s): public IP %s, private IP %s",
			t.custom, name, strings.Join(roles[name], "+"), ip, nodes[name].private)
		logCommand("Register "+name+" on "+ip, token.Redact(res.cmd), token.Redact(res.out), redactErr(token, res.err))
		if res.err != nil && t.customErr == nil {
			t.customErr = fmt.Errorf("register %v node %s to %s: %w; installer output so far:\n%s", roles[name], ip,
				t.custom, redactErr(token, res.err), tailLines(token.Redact(strings.TrimSpace(res.out)), 15))
		}
		// etcd-only and worker-only nodes run no apiserver, so check the cluster from a control-plane node.
		if t.customKube == nil && rancher.CountRole([][]string{roles[name]}, "controlplane") == 1 {
			t.customKube = nodeKube(product, ip)
		}
	}
}

// SnapshotCustom writes a marker ConfigMap and waits for an on-demand etcd snapshot of version i's
// custom cluster; the first call requests the snapshots of every provisioned version.
func (r *RancherDay1) SnapshotCustom(i int) {
	t := r.targets[i]
	r.requireSnapshotRun(t)
	r.snapshotOnce.Do(r.startSnapshots)
	Expect(t.snapErr).NotTo(HaveOccurred(), "request the etcd snapshot of %s", t.custom)

	gen := t.snapGen
	r.waitControlPlane(t, "etcd snapshot create", "20m",
		func(cp *rancher.ControlPlane) bool { return cp.SnapshotCreated(gen) },
		func(cp *rancher.ControlPlane) bool { return cp.SnapshotCreateFailed(gen) })

	var err error
	Eventually(func() error {
		t.snapshot, t.snapshotFile, err = rancher.NewSnapshot(listSnapshots(t.custom), t.snapBefore)
		return err
	}, "5m", "15s").Should(Succeed(), "snapshot object for generation %d of %s", gen, t.custom)
	resources.LogLevel("info", "Created etcd snapshot %s (%s) of %s", t.snapshot, t.snapshotFile, t.custom)

	r.openAndShoot(clusterListPath+"/"+rancher.FleetNamespace+"/"+t.custom+"#snapshots",
		t.snapshotFile, "custom-snapshot-"+t.Version)
}

func (r *RancherDay1) startSnapshots() {
	for _, t := range r.targets {
		if !t.customReady {
			continue
		}
		t.snapErr = InterceptGomegaFailure(func() {
			for _, args := range [][]string{
				{"delete", "configmap", day1Marker, "-n", "default", "--ignore-not-found"},
				{"create", "configmap", day1Marker, "-n", "default", "--from-literal=phase=before-snapshot"},
			} {
				out, err := t.customKube.kubectl(time.Minute, args...)
				logCommand("Marker on "+t.custom+" via "+t.customKube.via, kubectlLine(args...), out, err)
				Expect(err).NotTo(HaveOccurred(), "create marker configmap on %s", t.custom)
			}
			var err error
			t.snapBefore, err = rancher.SnapshotNames(listSnapshots(t.custom))
			Expect(err).NotTo(HaveOccurred())
			t.snapGen = bumpGeneration(t.custom, "etcdSnapshotCreate", `{"generation":%d}`)
		})
	}
}

// RestoreCustom restores version i's snapshot and checks the deleted marker is back; the first call
// starts the restore of every version that has a snapshot.
func (r *RancherDay1) RestoreCustom(i int) {
	t := r.targets[i]
	r.requireSnapshotRun(t)
	if t.snapshot == "" {
		Skip("no etcd snapshot was taken of " + t.custom)
	}
	r.restoreOnce.Do(r.startRestores)
	Expect(t.restoreErr).NotTo(HaveOccurred(), "start the restore of %s", t.custom)

	gen := t.restoreGen
	r.waitControlPlane(t, "etcd snapshot restore", "40m",
		func(cp *rancher.ControlPlane) bool { return cp.SnapshotRestored(gen) },
		func(cp *rancher.ControlPlane) bool { return cp.SnapshotRestoreFailed(gen) })

	get := []string{"get", "configmap", day1Marker, "-n", "default", "-o", "jsonpath={.data.phase}"}
	var out string
	Eventually(func() (err error) {
		out, err = t.customKube.kubectl(time.Minute, get...)
		return err
	}, "10m", "15s").Should(Succeed(), "marker configmap missing on %s after restoring %s", t.custom, t.snapshot)
	logCommand("Marker on "+t.custom+" after restoring "+t.snapshot, kubectlLine(get...), out, nil)
	waitClusterVersion(t.custom, t.customID, t.customKube, t.Version, len(r.ProvisionNodes), "20m")
	r.openAndShoot(clusterListPath, t.custom, "custom-restored-"+t.Version)
}

func (r *RancherDay1) startRestores() {
	del := []string{"delete", "configmap", day1Marker, "-n", "default"}
	for _, t := range r.targets {
		if t.snapshot == "" {
			continue
		}
		t.restoreErr = InterceptGomegaFailure(func() {
			out, err := t.customKube.kubectl(time.Minute, del...)
			logCommand("Delete marker on "+t.custom+" before restore", kubectlLine(del...), out, err)
			Expect(err).NotTo(HaveOccurred(), "delete marker configmap on %s before restore", t.custom)
			restore := fmt.Sprintf(`{"name":%q,"generation":%%d,"restoreRKEConfig":"none"}`, t.snapshot)
			t.restoreGen = bumpGeneration(t.custom, "etcdSnapshotRestore", restore)
		})
	}
}

// ImportStandalone waits for version i's imported cluster on its previous release; the first call
// launches every version's standalone nodes, installs them in parallel and imports them.
func (r *RancherDay1) ImportStandalone(i int) {
	r.requireImportRun()
	r.importOnce.Do(r.startImports)
	t := r.targets[i]
	Expect(t.importErr).NotTo(HaveOccurred(), "start %s on %s", t.imported, t.PreviousVersion)

	waitClusterVersion(t.imported, t.importID, t.importKube, t.PreviousVersion, len(r.ImportNodes), "20m")
	t.importReady = true
	r.checkCNI(t.imported, t.importKube, t.ImportCNI)
	r.openAndShoot(clusterListPath, t.imported, "imported-"+t.PreviousVersion)
}

func (r *RancherDay1) startImports() {
	var names []string
	owner, kinds := map[string]*day1Target{}, map[string]string{}
	for _, t := range r.targets {
		for i, roles := range r.ImportNodes {
			kind := "agent"
			if rancher.IsServer(roles) {
				kind = "server"
			}
			name := fmt.Sprintf("%s-%d-%s", t.imported, i+1, kind)
			names, owner[name], kinds[name] = append(names, name), t, kind
		}
	}
	nodes := r.launchNodesFor(names, owner, func(t *day1Target, err error) { t.importErr = err })

	var wg sync.WaitGroup
	for _, t := range r.targets {
		if t.importErr != nil {
			continue
		}
		var ips, privateIPs, servers, agents []string
		for _, name := range names {
			if owner[name] != t {
				continue
			}
			n := nodes[name]
			resources.LogLevel("info", "Standalone %s %s node %s: public IP %s, private IP %s",
				r.Product, kinds[name], name, n.public, n.private)
			ips, privateIPs = append(ips, n.public), append(privateIPs, n.private)
			if kinds[name] == "server" {
				servers = append(servers, n.public+" ("+n.private+")")
			} else {
				agents = append(agents, n.public+" ("+n.private+")")
			}
		}
		t.importKubectlIP, t.importKube = ips[0], nodeKube(r.Product, ips[0])
		wg.Add(1)
		go func(t *day1Target) {
			defer wg.Done()
			if t.importErr = r.installStandalone(t, ips, privateIPs[0]); t.importErr == nil {
				resources.LogLevel("info", "Standalone %s %s cluster %s installed; servers: %s; agents: %s",
					r.Product, t.PreviousVersion, t.imported, strings.Join(servers, ", "), orNone(agents))
			}
		}(t)
	}
	wg.Wait()

	for _, t := range r.targets {
		if t.importErr == nil {
			t.importErr = InterceptGomegaFailure(func() { r.importIntoRancher(t) })
		}
	}
}

// importIntoRancher creates the imported cluster in Rancher and applies its manifest on the standalone cluster.
func (r *RancherDay1) importIntoRancher(t *day1Target) {
	r.logNodeConfigs(t.imported + "-")
	id := createRancherCluster(t.imported, "", "")
	token := r.registrationToken(id, "import command",
		func(tk *rancher.RegistrationToken) string { return tk.InsecureCommand })
	cmd, err := rancher.ImportCommand(token.InsecureCommand, downstreamKubectl(r.Product))
	Expect(err).NotTo(HaveOccurred())
	// The token in the manifest URL registers clusters to this Rancher, so it is masked in the log.
	resources.LogLevel("info", "Importing %s into Rancher from node %s with: %s",
		t.imported, t.importKubectlIP, token.Redact(cmd))
	attempt := 0
	Eventually(func() error {
		attempt++
		out, runErr := onNodeStdin(t.importKubectlIP, cmd, 3*time.Minute)
		if runErr != nil {
			resources.LogLevel("warn", "Import attempt %d of %s on %s failed: %s\n%s", attempt, t.imported,
				t.importKubectlIP, token.Redact(runErr.Error()), token.Redact(out))

			return errors.New(token.Redact(runErr.Error()))
		}
		resources.LogLevel("info", "Import attempt %d of %s on %s output:\n%s", attempt, t.imported,
			t.importKubectlIP, token.Redact(strings.TrimSpace(out)))

		return nil
	}, "10m", "20s").Should(Succeed(), "apply rancher import manifest on %s", t.importKubectlIP)
	t.importID = id
}

// installStandalone starts the first server with cluster-init, then joins the other servers one at a time
// and the agents. It runs in parallel for several versions, so it returns errors instead of asserting.
func (r *RancherDay1) installStandalone(t *day1Target, ips []string, firstPrivateIP string) error {
	first := map[string]any{}
	if r.Product == "k3s" {
		// rke2 always runs embedded etcd; k3s needs cluster-init for servers to join.
		first["cluster-init"] = true
	}
	if err := r.prepareStandaloneNode(t, ips[0], "server", first); err != nil {
		return err
	}
	install := standaloneInstallCmd(r.Product, t.PreviousVersion, "server")
	out, err := onNode(ips[0], install, 15*time.Minute)
	logCommand("Install first "+r.Product+" server of "+t.imported+" on "+ips[0], install, out, err)
	if err != nil {
		return fmt.Errorf("install %s %s server on %s: %w", r.Product, t.PreviousVersion, ips[0], err)
	}

	var joinToken string
	deadline := time.Now().Add(5 * time.Minute)
	for {
		if joinToken, err = onNode(ips[0], "sudo cat /var/lib/rancher/"+r.Product+"/server/node-token",
			time.Minute); err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Second)
	}
	if err != nil {
		return fmt.Errorf("read join token from %s: %w", ips[0], err)
	}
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
		joinConfig := map[string]any{"server": joinURL, "token": joinToken}
		if prepErr := r.prepareStandaloneNode(t, ips[i], kind, joinConfig); prepErr != nil {
			return prepErr
		}
		install = standaloneInstallCmd(r.Product, t.PreviousVersion, kind)
		out, err = onNode(ips[i], install, 15*time.Minute)
		logCommand("Join "+r.Product+" "+kind+" "+ips[i]+" to "+t.imported+" at "+joinURL, install, out, err)
		if err != nil {
			return fmt.Errorf("join %s %s on %s: %w", kind, t.PreviousVersion, ips[i], err)
		}
	}

	return nil
}

// prepareStandaloneNode prepares the host for the node's flags and writes its config.yaml;
// owned holds the settings the test controls, which the flags may not override.
func (r *RancherDay1) prepareStandaloneNode(t *day1Target, ip, kind string, owned map[string]any) error {
	flags := r.ImportWorkerFlags
	if kind == "server" {
		flags = r.ImportServerFlags
		if t.ImportCNI != "" && rancher.FlagsCNI(flags) == "" {
			owned["cni"] = t.ImportCNI
		}
		for i := range r.ImportOptionalFiles {
			if err := fetchOptionalFile(ip, &r.ImportOptionalFiles[i]); err != nil {
				return err
			}
		}
	}
	if r.Product == "rke2" && rancher.IsCIS(flags) {
		// rke2 refuses to start with profile: cis until the etcd user and CIS sysctls exist.
		out, err := onNode(ip, cisHostPrep, 2*time.Minute)
		logCommand("Prepare "+ip+" for the rke2 CIS profile", cisHostPrep, out, err)
		if err != nil {
			return fmt.Errorf("prepare %s for the rke2 CIS profile: %w", ip, err)
		}
	}
	content, err := rancher.NodeConfig(flags, owned)
	if err != nil {
		return fmt.Errorf("build %s config for %s: %w", kind, ip, err)
	}
	if content == "" {
		return nil
	}

	return r.writeProductConfig(ip, content)
}

// fetchOptionalFile downloads one OPTIONAL_FILES entry, already validated by rancher.ParseOptionalFiles.
func fetchOptionalFile(ip string, f *rancher.OptionalFile) error {
	cmd := optionalFileCmd(f)
	out, err := onNode(ip, cmd, 2*time.Minute)
	logCommand("Fetch optional file "+f.Dest+" on "+ip, cmd, out, err)
	if err != nil {
		return fmt.Errorf("fetch optional file %s on %s: %w", f.Dest, ip, err)
	}

	return nil
}

// optionalFileCmd keeps every redirect on HTTPS, because the sha256 check is optional.
func optionalFileCmd(f *rancher.OptionalFile) string {
	dest := resources.ShellQuote(f.Dest)
	cmd := "sudo mkdir -p " + resources.ShellQuote(filepath.Dir(f.Dest)) +
		" && sudo curl -sfL --proto =https --proto-redir =https --retry 3 -o " + dest + " " +
		resources.ShellQuote(f.URL) + " && sudo chmod 644 " + dest
	if f.SHA256 != "" {
		cmd += " && echo " + resources.ShellQuote(f.SHA256+"  "+f.Dest) + " | sudo sha256sum -c -"
	}

	return cmd
}

// writeProductConfig writes /etc/rancher/<product>/config.yaml over stdin so the join token stays off
// command lines; logNodeConfigs logs the redacted result.
func (r *RancherDay1) writeProductConfig(ip, content string) error {
	dir := "/etc/rancher/" + r.Product
	file := dir + "/config.yaml"
	cmd := "sudo mkdir -p " + dir + " && sudo tee " + file + " >/dev/null && sudo chmod 600 " + file
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// A dedicated SSH session: several versions' nodes are configured at the same time.
	_, err := resources.RunCommandOnNodeWithStdinContext(ctx, cmd, ip, strings.NewReader(content))
	logCommand("Write "+file+" on "+ip, cmd, "", err)
	if err != nil {
		return fmt.Errorf("write %s config on %s: %w", r.Product, ip, err)
	}

	return nil
}

// CheckImportUpgradeDropdown screenshots version i's imported cluster edit dropdown and checks it offers the version.
func (r *RancherDay1) CheckImportUpgradeDropdown(i int) {
	t := r.targets[i]
	r.requireImport(t)
	r.checkDropdownRetry(clusterListPath+"/"+rancher.FleetNamespace+"/"+t.imported+"?mode=edit",
		importedSelect, "import-upgrade", t.Version, func(options []string) string {
			return otherProductList(options, r.Product)
		})
}

// otherProductList explains an imported cluster's version list that holds only the other product's versions
// besides the current one. The edit page picks k3s or rke2 releases once, from the management cluster in the
// browser store; on a fresh load that can still be missing, and it lists rke2 for a k3s cluster (archive 25).
func otherProductList(options []string, product string) string {
	own, other, otherName := "+k3s", "+rke2r", "rke2"
	if product == "rke2" {
		own, other, otherName = other, own, "k3s"
	}
	var mine, theirs int
	for _, o := range options {
		switch {
		case strings.Contains(o, "(current)"):
		case strings.Contains(o, own):
			mine++
		case strings.Contains(o, other):
			theirs++
		}
	}
	if mine > 0 || theirs == 0 {
		return ""
	}

	return fmt.Sprintf("the dashboard listed %d %s versions for a %s cluster (it loaded before knowing the "+
		"cluster's provider)", theirs, otherName, product)
}

// UpgradeImported waits for version i's imported cluster to reach the version under test; the first call
// requests the upgrade of every imported cluster through Rancher's version management.
func (r *RancherDay1) UpgradeImported(i int) {
	t := r.targets[i]
	r.requireImport(t)
	r.upgradeOnce.Do(r.startUpgrades)
	Expect(t.upgradeErr).NotTo(HaveOccurred(), "request the upgrade of %s to %s", t.imported, t.Version)

	waitClusterVersion(t.imported, t.importID, t.importKube, t.Version, len(r.ImportNodes), "40m")
	r.checkCNI(t.imported, t.importKube, t.ImportCNI)
	r.openAndShoot(clusterListPath, t.imported, "imported-upgraded-"+t.Version)
}

func (r *RancherDay1) startUpgrades() {
	field := r.Product + "Config" // k3sConfig or rke2Config on the management cluster
	for _, t := range r.targets {
		if !t.importReady {
			continue
		}
		t.upgradeErr = InterceptGomegaFailure(func() {
			// Rancher fills <product>Config once it has detected the distro; patching earlier would race it.
			Eventually(func() (string, error) {
				return rancherKubectl("get", "clusters.management.cattle.io", t.importID,
					"-o", "jsonpath={.spec."+field+".kubernetesVersion}")
			}, "10m", "15s").ShouldNot(BeEmpty(), "rancher never detected %s on %s", r.Product, t.imported)

			annotate := []string{
				"annotate", "--overwrite", "clusters.management.cattle.io", t.importID,
				"rancher.io/imported-cluster-version-management=true",
			}
			out, err := rancherKubectl(annotate...)
			logCommand("Enable version management on "+t.imported, kubectlLine(annotate...), out, err)
			Expect(err).NotTo(HaveOccurred(), "enable version management on %s", t.imported)
			patch := []string{
				"patch", "clusters.management.cattle.io", t.importID, "--type=merge",
				"-p", fmt.Sprintf(`{"spec":{%q:{"kubernetesVersion":%q}}}`, field, t.Version),
			}
			out, err = rancherKubectl(patch...)
			logCommand("Upgrade "+t.imported+" to "+t.Version, kubectlLine(patch...), out, err)
			Expect(err).NotTo(HaveOccurred(), "request upgrade of %s to %s", t.imported, t.Version)
		})
	}
}

type downstreamNode struct{ public, private string }

// launchNodesFor creates one EC2 instance per name at the same time and waits for SSH on each. A failure is
// reported to its owner through fail, once; nodes holds only the instances that came up.
func (r *RancherDay1) launchNodesFor(
	names []string, owner map[string]*day1Target, fail func(*day1Target, error),
) map[string]downstreamNode {
	nodes, errs := r.launchNodes(names)
	failed := map[*day1Target]bool{}
	for _, name := range names {
		if err := errs[name]; err != nil && !failed[owner[name]] {
			failed[owner[name]] = true
			fail(owner[name], fmt.Errorf("create node %s: %w", name, err))
		}
	}

	return nodes
}

// launchNodes creates the named EC2 instances in parallel. CreateInstances returns IPs in completion order,
// so each call creates one instance and the IPs stay matched to their names.
func (r *RancherDay1) launchNodes(names []string) (nodes map[string]downstreamNode, errs map[string]error) {
	nodes, errs = map[string]downstreamNode{}, map[string]error{}
	if len(names) == 0 {
		return nodes, errs
	}
	if err := r.ensureAWSClient(); err != nil {
		for _, n := range names {
			errs[n] = err
		}

		return nodes, errs
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			public, private, _, err := r.awsClient.CreateInstances(r.ResourceName + "-" + name)
			if err == nil && len(public) == 0 {
				err = errors.New("no public IP returned")
			}
			if err == nil {
				err = resources.WaitForSSHReadyWithTimeout(public[0], 10*time.Minute)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs[name] = err
				return
			}
			nodes[name] = downstreamNode{public: public[0], private: private[0]}
			r.nodeIPs[name] = public[0]
		}(name)
	}
	wg.Wait()

	return nodes, errs
}

// ensureAWSClient creates the client that launches downstream nodes, with the host cluster's key pair.
func (r *RancherDay1) ensureAWSClient() error {
	if r.awsClient != nil {
		return nil
	}
	client, err := aws.AddClient(r.cluster)
	if err != nil {
		return fmt.Errorf("create AWS client for downstream nodes: %w", err)
	}
	if keyErr := client.UseInstanceSSHKey(context.Background(), r.cluster.ServerIPs[0]); keyErr != nil {
		return keyErr
	}
	r.awsClient = client

	return nil
}

// requireSnapshotRun skips the etcd snapshot/restore steps when the run deselected them, e.g. GA post-release.
func (r *RancherDay1) requireSnapshotRun(t *day1Target) {
	if !r.RunSnapshot {
		Skip("etcd snapshot/restore not selected (runSnapshot=false)")
	}
	r.requireProvisionRun()
	if !t.customReady {
		Skip("custom cluster " + t.custom + " was not provisioned")
	}
}

func (r *RancherDay1) requireImport(t *day1Target) {
	r.requireImportRun()
	if !t.importReady {
		Skip("standalone cluster " + t.imported + " was not imported")
	}
}
