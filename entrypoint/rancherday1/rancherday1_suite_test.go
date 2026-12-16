package rancherday1

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rancher/distros-test-framework/config"
	"github.com/rancher/distros-test-framework/entrypoint"
	"github.com/rancher/distros-test-framework/internal/pkg/customflag"
	"github.com/rancher/distros-test-framework/internal/pkg/qase"
	"github.com/rancher/distros-test-framework/internal/pkg/rancher"
	"github.com/rancher/distros-test-framework/internal/pkg/testcase"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/ginkgo/v2/types"
	. "github.com/onsi/gomega"
)

var (
	cluster        *driver.Cluster
	infraConfig    *driver.InfraConfig
	flags          *customflag.FlagConfig
	cfg            *config.Env
	day1           *testcase.RancherDay1
	reportSummary  string
	reportErr      error
	err            error
	kdmSource      string
	version        string
	provisionNodes string
	importNodes    string
	forceReset     bool
	provisionCNI   string
	importCNI      string
	importServer   string
	importWorker   string
	importFiles    string
	runProvision   bool
	runImport      bool
	runReboot      bool
	runSnapshot    bool
	provisionType  string
	releaseChecks  bool
	qaseCaseSet    string
	versionList    string
	previousList   string
	qaseRunList    string
	// day1Targets are the versions the provision and import workflows run on; the specs are built per entry.
	day1Targets []testcase.Target
	// qaseRuns lines up with day1Targets: version i's results go to run qaseRuns[i]. Empty: QASE_RUN_ID.
	qaseRuns []int64
)

// envFlags maps suite flags to config/.env variables used when the flag is not on the command line.
var envFlags = map[string]string{
	"destroy":                    "DESTROY",
	"certManagerVersion":         "CERT_MANAGER_VERSION",
	"chartsVersion":              "CHARTS_VERSION",
	"chartsRepoName":             "CHARTS_REPO_NAME",
	"chartsRepoUrl":              "CHARTS_REPO_URL",
	"chartsArgs":                 "CHARTS_ARGS",
	"kdmSource":                  "KDM_SOURCE",
	"k8sVersion":                 "K8S_VERSION",
	"provisionNodes":             "PROVISION_NODES",
	"importNodes":                "IMPORT_NODES",
	"rancherForcePasswordChange": "RANCHER_FORCE_PASSWORD_CHANGE",
	"provisionCni":               "PROVISION_CNI",
	"runProvision":               "RUN_PROVISION",
	"runImport":                  "RUN_IMPORT",
	"runReboot":                  "RUN_REBOOT",
	"runSnapshot":                "RUN_SNAPSHOT",
	"provisionType":              "PROVISION_TYPE",
	"releaseChecks":              "RELEASE_CHECKS",
	"versions":                   "VERSIONS",
	"k8sPreviousVersions":        "K8S_PREVIOUS_VERSIONS",
	"qaseRunIds":                 "QASE_RUN_IDS",
	"qaseCaseSet":                "QASE_CASE_SET",
	"importCni":                  "IMPORT_CNI",
	"importServerFlags":          "IMPORT_SERVER_FLAGS",
	"importWorkerFlags":          "IMPORT_WORKER_FLAGS",
	"importOptionalFiles":        "IMPORT_OPTIONAL_FILES",
}

func TestMain(m *testing.M) {
	flags = &customflag.ServiceFlag
	flag.Var(&flags.Destroy, "destroy", "Destroy cluster after test")
	flag.StringVar(&flags.CertManager.Version, "certManagerVersion", "v1.16.1", "cert-manager version")
	flag.StringVar(&flags.Charts.Version, "chartsVersion", "", "rancher helm chart version")
	flag.StringVar(&flags.Charts.RepoName, "chartsRepoName", "", "rancher helm chart repo name")
	flag.StringVar(&flags.Charts.RepoUrl, "chartsRepoUrl", "", "rancher helm chart repo url")
	flag.StringVar(&flags.Charts.Args, "chartsArgs", "", "rancher helm additional args, comma separated")
	flag.StringVar(&kdmSource, "kdmSource", "", "KDM data.json https URL or kontainer-driver-metadata PR URL")
	flag.StringVar(&version, "k8sVersion", "", "optional; must equal INSTALL_VERSION, the version Rancher is deployed on")
	flag.StringVar(&versionList, "versions", "",
		"required: comma-separated versions the provision and import workflows run on, one per minor, incl. INSTALL_VERSION")
	flag.StringVar(&previousList, "k8sPreviousVersions", "",
		"comma-separated released versions the imported clusters start on, one per entry of versions (runImport=true)")
	flag.StringVar(&qaseRunList, "qaseRunIds", "",
		"comma-separated Qase run numbers, one per entry of versions; empty means no Qase reporting")
	flag.StringVar(&provisionNodes, "provisionNodes", rancher.DefaultCustomLayout,
		"custom cluster nodes as roles:count groups, roles joined by + (etcd, controlplane|cp, worker)")
	flag.StringVar(&importNodes, "importNodes", rancher.DefaultImportLayout,
		"imported cluster nodes: etcd+controlplane:N servers, then worker:N agents")
	flag.BoolVar(&forceReset, "rancherForcePasswordChange", true,
		"with destroy=false, make Rancher ask for a new admin password at the next UI login")
	flag.StringVar(&provisionCNI, "provisionCni", "", "rke2 only: custom cluster cni, e.g. cilium; empty is the rke2 default")
	flag.StringVar(&importCNI, "importCni", "", "rke2 only: standalone cluster cni; empty is the rke2 default")
	flag.StringVar(&importServer, "importServerFlags", "",
		`rke2 only: standalone server config.yaml lines, e.g. "profile: cis\npod-security-admission-config-file: /x"`)
	flag.StringVar(&importWorker, "importWorkerFlags", "", "rke2 only: standalone agent config.yaml lines")
	flag.StringVar(&importFiles, "importOptionalFiles", "",
		"rke2 only: space-separated dest,url[,sha256] files fetched on standalone servers before rke2 starts")
	flag.BoolVar(&runProvision, "runProvision", true, "run the custom cluster provision workflow")
	flag.BoolVar(&runSnapshot, "runSnapshot", true,
		"take an etcd snapshot of the provisioned custom cluster and restore it (needs runProvision)")
	flag.StringVar(&provisionType, "provisionType", testcase.ProvisionTypeCustom,
		"how the provisioned cluster gets its nodes: custom (registered EC2 nodes) or nodedriver (Rancher EC2 machine pools)")
	flag.BoolVar(&runImport, "runImport", true, "run the standalone cluster import+upgrade workflow")
	flag.BoolVar(&runReboot, "runReboot", true, "reboot the host cluster nodes and check Rancher comes back")
	flag.BoolVar(&releaseChecks, "releaseChecks", true,
		"run scripts/release_checks.sh for the version under test before creating infrastructure")
	flag.StringVar(&qaseCaseSet, "qaseCaseSet", "rc",
		"Qase cases reported to qaseRunIds: rc (169,171,173,176,195) or postrelease (216,281)")
	flag.Parse()

	cfg, err = config.AddEnv()
	if err != nil {
		resources.LogLevel("error", "error adding env vars: %w\n", err)
		os.Exit(1)
	}
	// config/.env is only loaded by AddEnv, so flags fall back to it afterwards.
	if err = customflag.FillFromEnv(flag.CommandLine, envFlags); err != nil {
		resources.LogLevel("error", "%v\n", err)
		os.Exit(1)
	}
	customflag.ValidateVersionFormat()
	customflag.ValidateRancherChartsFlags()

	// The host cluster (INSTALL_VERSION) runs the RC under test; the day-1 clusters use the same version.
	if version, err = rancher.VersionUnderTest(cfg.InstallVersion, version); err != nil {
		resources.LogLevel("error", "%v\n", err)
		os.Exit(1)
	}

	if day1Targets, qaseRuns, err = testcase.ParseTargets(versionList, previousList, qaseRunList, version,
		runImport); err != nil {
		resources.LogLevel("error", "%v\n", err)
		os.Exit(1)
	}

	// Check the layouts and data.json before paying for infrastructure.
	day1Cfg := testcase.RancherDay1Config{
		Product: cfg.Product, Version: version, Targets: day1Targets,
		ResourceName: cfg.ResourceName, ForcePasswordChange: forceReset,
		RunProvision: runProvision, RunImport: runImport, RunReboot: runReboot, RunSnapshot: runSnapshot,
		ProvisionType: provisionType,
	}
	if _, ok := qaseCaseSets[qaseCaseSet]; !ok {
		resources.LogLevel("error", "qaseCaseSet must be rc or postrelease, got %q\n", qaseCaseSet)
		os.Exit(1)
	}
	resources.LogLevel("info", "Workflows: provision=%t (%s), snapshot/restore=%t, import+upgrade=%t, host reboot=%t; "+
		"Qase case set %s", runProvision, provisionType, runProvision && runSnapshot, runImport, runReboot, qaseCaseSet)
	day1Cfg.ProvisionNodes, day1Cfg.ImportNodes = parseLayouts()
	validateNodeOptions(&day1Cfg)
	validateDay1(&day1Cfg)
	day1Targets = day1Cfg.Targets
	logTargets()
	validateQaseRuns()
	entrypoint.ValidateRancherDeploy(cfg, flags)
	checkReleaseArtifacts(releaseVersions())
	cluster, infraConfig = entrypoint.SetupClusterInfra(cfg)
	if infraConfig != nil && infraConfig.InfraProvisioner != nil {
		day1Cfg.RunID = infraConfig.InfraProvisioner.RunID
	}
	day1 = testcase.NewRancherDay1(cluster, &day1Cfg)
	os.Exit(m.Run())
}

func TestRancherDay1Suite(t *testing.T) {
	RegisterFailHandler(entrypoint.FailWithReport)

	// A full run outlasts Ginkgo's 1h default; follow -timeout (Jenkins TIMEOUT) instead.
	suiteConfig, reporterConfig := GinkgoConfiguration()
	deadline, hasDeadline := t.Deadline()
	suiteConfig.Timeout = customflag.SuiteTimeout(suiteConfig.Timeout,
		customflag.FlagGiven(flag.CommandLine, "ginkgo.timeout"), deadline, hasDeadline, time.Now(), 10*time.Minute)
	resources.LogLevel("info", "Ginkgo suite timeout %s", suiteConfig.Timeout)

	RunSpecs(t, "Rancher Day-1 Operations Test Suite", suiteConfig, reporterConfig)
}

// checkReleaseArtifacts fails the run before provisioning when a build of a version (comma-separated) is
// not published, e.g. an rke2-upgrade image missing from the staging registry.
func checkReleaseArtifacts(version string) {
	if !releaseChecks {
		resources.LogLevel("info", "Release artifact checks skipped (releaseChecks=false)")
		return
	}
	script := filepath.Join(resources.BasePath(), "scripts", "release_checks.sh")
	// The host nodes install INSTALL_VERSION from RPMs on RHEL/SLES 16, so their repository is checked too.
	rpmTargets := testcase.RPMTargets(cfg.Product, cfg.NodeOS, cfg.Arch, os.Getenv("INSTALL_METHOD"))
	out, err := testcase.CheckReleaseArtifacts(script, version, rpmTargets, 15*time.Minute)
	resources.LogLevel("info", "Release artifact checks for %s (RPM targets %q):\n%s", version, rpmTargets,
		strings.TrimSpace(out))
	if err != nil {
		resources.LogLevel("error", "release artifacts for %s are incomplete (%v); "+
			"see the FAILURE SUMMARY above, or set RELEASE_CHECKS=false to skip\n", version, err)
		os.Exit(1)
	}
}

func parseLayouts() (custom, imported [][]string) {
	custom, err := rancher.ParseLayout(provisionNodes)
	if err == nil {
		err = rancher.ValidateCustomLayout(custom)
	}
	if err != nil {
		resources.LogLevel("error", "provisionNodes: %v\n", err)
		os.Exit(1)
	}

	imported, err = rancher.ParseLayout(importNodes)
	if err == nil {
		err = rancher.ValidateImportLayout(imported)
	}
	if err != nil {
		resources.LogLevel("error", "importNodes: %v\n", err)
		os.Exit(1)
	}
	resources.LogLevel("info", "Provision cluster nodes %q, imported cluster nodes %q", provisionNodes, importNodes)

	return custom, imported
}

// validateNodeOptions checks the rke2-only cni, flags and files options and fills them into cfg.
func validateNodeOptions(cfg *testcase.RancherDay1Config) {
	fail := func(format string, args ...any) {
		resources.LogLevel("error", format+"\n", args...)
		os.Exit(1)
	}
	switch provisionType {
	case testcase.ProvisionTypeCustom:
	case testcase.ProvisionTypeNodeDriver:
		// Rancher's cloud credential needs static keys; only their presence is checked.
		if os.Getenv("AWS_ACCESS_KEY_ID") == "" || os.Getenv("AWS_SECRET_ACCESS_KEY") == "" {
			fail("provisionType=nodedriver needs AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY")
		}
	default:
		fail("provisionType must be %s or %s, got %q", testcase.ProvisionTypeCustom, testcase.ProvisionTypeNodeDriver,
			provisionType)
	}
	if cfg.Product != "rke2" && importServer+importWorker+importFiles != "" {
		fail("importServerFlags, importWorkerFlags and importOptionalFiles are rke2-only")
	}
	for name, cni := range map[string]string{"provisionCni": provisionCNI, "importCni": importCNI} {
		if verr := rancher.ValidateCNI(cfg.Product, cni); verr != nil {
			fail("%s: %v", name, verr)
		}
	}

	var perr error
	if cfg.ImportServerFlags, perr = rancher.ParseFlags(importServer); perr != nil {
		fail("importServerFlags: %v", perr)
	}
	if cfg.ImportWorkerFlags, perr = rancher.ParseFlags(importWorker); perr != nil {
		fail("importWorkerFlags: %v", perr)
	}
	// Fail before provisioning if the flags collide with config the test writes itself.
	owned := map[string]any{"server": "", "token": "", "cluster-init": true}
	if importCNI != "" {
		owned["cni"] = importCNI
	}
	if _, perr = rancher.NodeConfig(cfg.ImportServerFlags, owned); perr != nil {
		fail("importServerFlags: %v", perr)
	}
	if _, perr = rancher.NodeConfig(cfg.ImportWorkerFlags, map[string]any{"server": "", "token": ""}); perr != nil {
		fail("importWorkerFlags: %v", perr)
	}
	if cfg.ImportOptionalFiles, perr = rancher.ParseOptionalFiles(importFiles); perr != nil {
		fail("importOptionalFiles: %v", perr)
	}
}

// validateDay1 checks the versions against data.json, sets cfg.DataURL and resolves the rke2 CNIs.
func validateDay1(cfg *testcase.RancherDay1Config) {
	product := cfg.Product
	if kdmSource == "" || version == "" {
		resources.LogLevel("error", "kdmSource and INSTALL_VERSION are required\n")
		os.Exit(1)
	}
	var versions []string
	for _, t := range cfg.Targets {
		versions = append(versions, t.Version)
		if !cfg.RunImport {
			continue
		}
		// Only the import+upgrade workflow starts a cluster on the previous release.
		if t.PreviousVersion == "" {
			resources.LogLevel("error", "a previous release (k8sPreviousVersions) is required for %s when runImport=true\n",
				t.Version)
			os.Exit(1)
		}
		versions = append(versions, t.PreviousVersion)
	}
	for _, v := range versions {
		if verr := rancher.ValidateVersion(product, v); verr != nil {
			resources.LogLevel("error", "%v\n", verr)
			os.Exit(1)
		}
	}
	// Each imported cluster is upgraded to its version, so a newer or equal start would be a downgrade.
	for _, t := range cfg.Targets {
		if cfg.RunImport && (strings.Contains(t.PreviousVersion, "-rc") || !rancher.OlderRelease(t.PreviousVersion, t.Version)) {
			resources.LogLevel("error", "previous release %s must be a released version older than %s\n",
				t.PreviousVersion, t.Version)
			os.Exit(1)
		}
	}

	ctx := context.Background()
	dataURL, baseBranch, rerr := rancher.ResolveDataURL(ctx, rancher.GitHubAPI, kdmSource)
	if rerr == nil && baseBranch != "" {
		// A PR for another Rancher line would test KDM data that this Rancher never reads.
		rerr = rancher.CheckKDMBranch(baseBranch, flags.Charts.Version)
	}
	if rerr != nil {
		resources.LogLevel("error", "%v\n", rerr)
		os.Exit(1)
	}
	cfg.KDMSource, cfg.KDMBranch = kdmSource, baseBranch
	releases, ferr := rancher.FetchReleases(ctx, dataURL, product)
	if ferr != nil {
		resources.LogLevel("error", "%v\n", ferr)
		os.Exit(1)
	}
	rels := map[string]rancher.Release{}
	for _, v := range versions {
		rel, ok := rancher.FindRelease(releases, v)
		if !ok {
			resources.LogLevel("error", "%s is not in %s\n", v, dataURL)
			os.Exit(1)
		}
		rels[v] = rel
		resources.LogLevel("info", "KDM %s: rancher %s..%s", v, rel.MinChannelServerVersion, rel.MaxChannelServerVersion)
	}
	resources.LogLevel("info", "Using KDM data %s", dataURL)
	cfg.DataURL = dataURL
	if product == "rke2" {
		for i := range cfg.Targets {
			t := &cfg.Targets[i]
			resolveCNIs(cfg, t, rels[t.Version], rels[t.PreviousVersion])
		}
	}
}

// resolveCNIs picks the CNI each selected rke2 workflow's cluster must run. An empty provisionCni takes
// KDM's default, which the dashboard preselects; the standalone cluster defaults to rke2's own, canal.
func resolveCNIs(cfg *testcase.RancherDay1Config, t *testcase.Target, current, previous rancher.Release) {
	var err error
	if cfg.RunProvision {
		t.ProvisionCNI, err = rancher.ResolveCNI(&current, provisionCNI, current.ServerArgs.CNI.Default)
		if err != nil {
			resources.LogLevel("error", "provisionCni for %s: %v\n", t.Version, err)
			os.Exit(1)
		}
	}
	if cfg.RunImport {
		importChoice := importCNI
		if importChoice == "" {
			importChoice = rancher.FlagsCNI(cfg.ImportServerFlags)
		}
		if t.ImportCNI, err = rancher.ResolveCNI(&previous, importChoice, "canal"); err != nil {
			resources.LogLevel("error", "importCni for %s: %v\n", t.PreviousVersion, err)
			os.Exit(1)
		}
	}
	resources.LogLevel("debug", "%s: provision cluster cni %q (KDM default %q); standalone cluster cni %q",
		t.Version, t.ProvisionCNI, current.ServerArgs.CNI.Default, t.ImportCNI)
}

// qaseCaseSets maps each Qase case to its specs, per job kind; a case passes only when all of them pass.
var qaseCaseSets = map[string]qase.CaseSpecs{
	"rc": {
		// 171 Install on a Cluster: host cluster, cert-manager and Rancher, then a host reboot.
		171: {specStartUp, specNodes, specPods, specCertManager, specRancher, specConnect, specReboot},
		// 195 KDM PR against the Rancher line's branch.
		195: {specKDMSource, specLoadKDM},
		// 173 provision a custom cluster.
		173: {specCreateDropdown, specProvision},
		// 176 etcd snapshot and restore.
		176: {specSnapshot, specRestore},
		// 169 import a cluster and upgrade it through Rancher.
		169: {specImport, specImportDropdown, specUpgrade},
	},
	"postrelease": {
		// 281 "Rancher Prime: Install on a Cluster (Post-release)": host cluster, cert-manager, Rancher, host reboot.
		281: {specStartUp, specNodes, specPods, specCertManager, specRancher, specConnect, specReboot},
		// 216 provision a custom cluster on the released version, then etcd snapshot and restore.
		216: {specLoadKDM, specCreateDropdown, specProvision, specSnapshot, specRestore},
	},
}

// reportedCases is the selected case set minus the cases of deselected workflows, which never ran,
// and minus the snapshot/restore specs when that optional step is off.
func reportedCases() qase.CaseSpecs {
	var off []string
	if !runProvision {
		off = append(off, specCreateDropdown, specProvision, specSnapshot, specRestore)
	}
	if !runImport {
		off = append(off, specImport, specImportDropdown, specUpgrade)
	}
	if !runReboot {
		off = append(off, specReboot)
	}

	cases := qaseCaseSets[qaseCaseSet].Without(off...)
	if !runSnapshot {
		// Optional steps: cases are reported on the specs that ran (e.g. postrelease 216 = KDM, dropdown, provision).
		cases = cases.Minus(specSnapshot, specRestore)
	}

	return cases
}

// hostTarget is the entry of day1Targets on the version Rancher is deployed on (ParseTargets requires it):
// its Qase run also gets the one-time cases (install, KDM, reboot), so they are reported once.
func hostTarget() int {
	return slices.IndexFunc(day1Targets, func(t testcase.Target) bool { return t.Version == version })
}

// runCases is what version i's Qase run receives: its per-version cases, plus the one-time ones on the host's run.
func runCases(i int) qase.CaseSpecs {
	v := day1Targets[i].Version
	return reportedCases().ForTarget(perVersionSpecs, func(spec string) string { return forVersion(spec, v) },
		i == hostTarget())
}

// validateQaseRuns checks, before any infrastructure, that each run in QASE_RUN_IDS exists and contains the
// cases its version's results go to. QASE_RUN_IDS alone turns reporting on; REPORT_TO_QASE isn't read.
func validateQaseRuns() {
	if len(qaseRuns) == 0 {
		resources.LogLevel("info", "Qase reporting is off: QASE_RUN_IDS is empty")
		return
	}
	client, qerr := qase.AddQase()
	if qerr != nil {
		resources.LogLevel("error", "connect to Qase to check QASE_RUN_IDS: %v\n", qerr)
		os.Exit(1)
	}
	for i, runID := range qaseRuns {
		have, rerr := client.RunCaseIDs(context.Background(), runID)
		if rerr != nil {
			resources.LogLevel("error", "QASE_RUN_IDS entry %d for %s: %v\n", runID, day1Targets[i].Version, rerr)
			os.Exit(1)
		}
		var missing []string
		for id := range runCases(i) {
			if !slices.Contains(have, id) {
				missing = append(missing, strconv.FormatInt(id, 10))
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			resources.LogLevel("error", "Qase run %d (%s) lacks cases %s\n", runID, day1Targets[i].Version,
				strings.Join(missing, ", "))
			os.Exit(1)
		}
		resources.LogLevel("info", "Qase run %d receives %s results", runID, day1Targets[i].Version)
	}
}

func logTargets() {
	for i, t := range day1Targets {
		run := "no Qase run"
		if len(qaseRuns) > 0 {
			run = "Qase run " + strconv.FormatInt(qaseRuns[i], 10)
		}
		resources.LogLevel("info", "Version %d/%d: %s (import starts on %q; cni provision=%q import=%q); results to %s",
			i+1, len(day1Targets), t.Version, t.PreviousVersion, t.ProvisionCNI, t.ImportCNI, run)
	}
}

// releaseVersions lists every version under test (the host's among them) for release_checks.sh.
func releaseVersions() string {
	list := make([]string, len(day1Targets))
	for i, t := range day1Targets {
		list[i] = t.Version
	}

	return strings.Join(list, ",")
}

// One suite covers several Qase cases, so results go per case instead of to QASE_TEST_CASE_ID.
var _ = ReportAfterSuite("Rancher Day-1 Operations Test Suite", func(report Report) {
	writeEvidence(report.SpecReports)
	if len(qaseRuns) == 0 {
		resources.LogLevel("info", "Qase reporting is off: QASE_RUN_IDS is empty")
		return
	}
	client, qerr := qase.AddQase()
	if qerr != nil {
		resources.LogLevel("error", "report rancherday1 results to Qase: %v", qerr)
		return
	}
	for i, runID := range qaseRuns {
		qerr = errors.Join(qerr, client.SpecReportCaseResultsToRun(client.Ctx, cluster, &report, runCases(i), runID,
			reportSummary))
	}
	if qerr != nil {
		resources.LogLevel("error", "report rancherday1 results to Qase: %v", qerr)
	}
})

// writeEvidence writes the KDM issue comment, its sections in the order the manual validations use.
func writeEvidence(specs types.SpecReports) {
	each := func(names ...string) []string {
		var out []string
		for _, t := range day1Targets {
			for _, n := range names {
				out = append(out, forVersion(n, t.Version))
			}
		}
		return out
	}
	sections := []testcase.EvidenceSection{
		{Title: "Rancher install", Specs: []string{specConnect}},
		{Title: "Check KDM", Specs: each(specCreateDropdown, specImportDropdown)},
		{Title: "Provisioning Clusters, take and restore snapshots", Specs: each(specProvision, specSnapshot, specRestore)},
		{Title: "Import and Upgrade", Specs: each(specImport, specUpgrade)},
		{Title: "Final cluster list before and after the host reboot", Specs: []string{specReboot}},
	}
	// The short comment keeps the three views the KDM issue needs: both dropdowns and the final cluster list.
	short := []testcase.EvidenceSection{
		{Title: "Create cluster dropdown", Specs: each(specCreateDropdown)},
		{Title: "Imported cluster upgrade dropdown", Specs: each(specImportDropdown)},
		{
			Title: "Final cluster list before the host reboot", Specs: []string{specReboot},
			Shot: func(path string) bool { return strings.Contains(path, testcase.PreRebootShot) },
		},
	}
	heading := strings.ToUpper(cfg.Product)
	if qaseCaseSet == "postrelease" {
		heading += " POST RELEASE"
	}
	for _, w := range []struct {
		write    func([]types.SpecReport, string, []testcase.EvidenceSection) (string, error)
		sections []testcase.EvidenceSection
	}{{day1.WriteEvidence, sections}, {day1.WriteShortEvidence, short}} {
		path, err := w.write(specs, heading, w.sections)
		if err != nil {
			resources.LogLevel("warn", "write the KDM evidence: %v", err)
			continue
		}
		resources.LogLevel("info", "KDM evidence and issue comment: %s", path)
	}
}

var _ = AfterSuite(func() {
	day1.Cleanup(bool(flags.Destroy))
	entrypoint.AfterSuite(&cluster, &infraConfig, &reportSummary, &reportErr)()
})
