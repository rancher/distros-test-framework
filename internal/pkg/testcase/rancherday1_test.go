package testcase

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/onsi/gomega"
)

func TestWebhookRolledOut(t *testing.T) {
	for status, want := range map[string]bool{
		"3/3 1/1/1": true,
		"2/3 1/1/1": false, // new spec not observed yet
		"3/3 0/1/1": false, // old pod still serving
		"3/3 1/0/1": false, // new pod not ready
		"3/3 //1":   false, // jsonpath leaves empty fields while the pod starts
		"":          false,
		"1/1 0/0/0": false, // scaled to zero serves nothing
	} {
		if got := webhookRolledOut(status); got != want {
			t.Errorf("webhookRolledOut(%q) = %v, want %v", status, got, want)
		}
	}
}

func TestTailLines(t *testing.T) {
	if got := tailLines("a\nb", 5); got != "a\nb" {
		t.Errorf("short output changed: %q", got)
	}
	if got := tailLines("1\n2\n3\n4", 2); got != "... (2 earlier lines)\n3\n4" {
		t.Errorf("tailLines = %q", got)
	}
}

func TestLogChange(t *testing.T) {
	var last string
	logChange(&last, "w", "ready=false")
	logChange(&last, "w", "ready=false")
	if last != "ready=false" {
		t.Fatalf("last = %q", last)
	}
	logChange(&last, "w", "ready=true")
	if last != "ready=true" {
		t.Fatalf("state change not recorded: %q", last)
	}
}

func TestCheckNodes(t *testing.T) {
	const rc = "v1.37.3-rc1+k3s1"
	if err := checkNodes("ip-1="+rc+"=True ip-2="+rc+"=True ", rc, 2); err != nil {
		t.Fatalf("ready upgraded nodes: %v", err)
	}
	for listing, why := range map[string]string{
		"ip-1=" + rc + "=True ip-2=" + rc + "=False":   "a node on the version but not Ready",
		"ip-1=" + rc + "=True ip-2=" + rc + "=Unknown": "a node whose kubelet stopped reporting",
		"ip-1=" + rc + "=True ip-2=" + rc + "=":        "a node without a Ready condition yet",
		"ip-1=" + rc + "=True ip-2=v1.37.2+k3s1=True":  "a node not upgraded",
		"ip-1=" + rc + "=True":                         "a missing node",
		"":                                             "no nodes",
	} {
		if checkNodes(listing, rc, 2) == nil {
			t.Errorf("checkNodes accepted %s: %q", why, listing)
		}
	}
}

// The snapshot/restore wait relies on StopTrying(...).Now() inside a func(g Gomega) poll ending the
// wait at once with its message, instead of polling until the timeout.
func TestStopTryingEndsWaitAtOnce(t *testing.T) {
	var msg string
	g := gomega.NewGomega(func(m string, _ ...int) { msg = m })
	start := time.Now()
	g.Eventually(func(g gomega.Gomega) {
		gomega.StopTrying("rancher reports etcd snapshot create Failed").Now()
		g.Expect(true).To(gomega.BeFalse())
	}, "20m", "20s").Should(gomega.Succeed())
	if elapsed := time.Since(start); elapsed > 5*time.Second || !strings.Contains(msg, "Failed") {
		t.Fatalf("StopTrying took %s, message %q", elapsed, msg)
	}
}

func TestUnreadyCattleDeployments(t *testing.T) {
	out := "cattle-system/rancher=3/3\n" +
		"cattle-provisioning-capi-system/capi-controller-manager=/1\n" + // no pod ready yet
		"cattle-fleet-system/fleet-controller=1/2\n" +
		"cattle-system/scaled-down=/0\n" +
		"kube-system/coredns=0/2\n" // not a Rancher deployment
	got := unreadyCattleDeployments(out)
	want := []string{
		"cattle-provisioning-capi-system/capi-controller-manager=/1", "cattle-fleet-system/fleet-controller=1/2",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("unreadyCattleDeployments = %q, want %q", got, want)
	}
}

func TestTurtlesVersion(t *testing.T) {
	for _, c := range []struct{ feature, setting, want string }{
		{"/true", "/v0.26.0", "v0.26.0"},
		{"true/false", "v0.27.0/v0.26.0", "v0.27.0"},
		{"false/true", "/v0.26.0", ""},
		{"", "", ""}, // older Rancher: no turtles feature
	} {
		if got := turtlesVersion(c.feature, c.setting); got != c.want {
			t.Errorf("turtlesVersion(%q, %q) = %q, want %q", c.feature, c.setting, got, c.want)
		}
	}
}

func TestUnsettledApps(t *testing.T) {
	apps := "cattle-system/rancher-webhook=deployed@108.0.0\n" +
		"cattle-fleet-system/fleet=deployed@109.0.0\n"
	for _, c := range []struct {
		name, apps, want string
		pending          []string
	}{
		{"all deployed, turtles off", apps, "", nil},
		{"turtles missing", apps, "v0.26.0", []string{"cattle-turtles-system/rancher-turtles missing (want v0.26.0)"}},
		{
			"turtles pending after an interrupted install",
			apps + "cattle-turtles-system/rancher-turtles=pending-install@v0.26.0\n", "v0.26.0",
			[]string{"cattle-turtles-system/rancher-turtles=pending-install@v0.26.0"},
		},
		{
			"turtles old version",
			apps + "cattle-turtles-system/rancher-turtles=deployed@v0.25.0\n", "v0.26.0",
			[]string{"cattle-turtles-system/rancher-turtles=deployed@v0.25.0 (want v0.26.0)"},
		},
		{"turtles ready", apps + "cattle-turtles-system/rancher-turtles=deployed@v0.26.0\n", "v0.26.0", nil},
		{
			"turtles present, no version expected",
			apps + "cattle-turtles-system/rancher-turtles=deployed@111.0.0+up0.28.0\n", "", nil,
		},
		{
			"other app failed", apps + "cattle-system/rancher-scc=failed@1.0.0\n", "",
			[]string{"cattle-system/rancher-scc=failed@1.0.0"},
		},
	} {
		if got := unsettledApps(c.apps, c.want); !reflect.DeepEqual(got, c.pending) {
			t.Errorf("%s: unsettledApps = %q, want %q", c.name, got, c.pending)
		}
	}
}

func TestImagePullFailures(t *testing.T) {
	pods := `{"items":[
	 {"metadata":{"name":"apply-rke2-master-plan-on-n1"},"status":{
	   "initContainerStatuses":[{"image":"rancher/kubectl:v1.37","state":{"terminated":{}}}],
	   "containerStatuses":[{"image":"registry.example.com/rancher/rke2-upgrade:v1.37.3-rc2-rke2r1",
	     "state":{"waiting":{"reason":"ImagePullBackOff","message":"Back-off pulling image"}}}]}},
	 {"metadata":{"name":"apply-rke2-worker-plan-on-n2"},"status":{
	   "initContainerStatuses":[{"image":"rancher/kubectl:v1.37","state":{"waiting":{"reason":"PodInitializing"}}}]}}]}`
	got, err := imagePullFailures(pods)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"apply-rke2-master-plan-on-n1: registry.example.com/rancher/rke2-upgrade:v1.37.3-rc2-rke2r1: " +
		"ImagePullBackOff: Back-off pulling image"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("imagePullFailures = %q, want %q", got, want)
	}
	if _, err = imagePullFailures("not json"); err == nil {
		t.Error("invalid JSON accepted")
	}
}

func TestCheckReleaseArtifacts(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "release_checks.sh")
	// Stands in for release_checks.sh: fails like a missing upgrade image unless given the GA version.
	body := `[ "$1" = -v ] || exit 9
if [ -n "$RPM_TARGETS" ]; then echo "FAIL: $2: RPM repository or RPM verification failed for $RPM_TARGETS."; exit 1; fi
if [ "$2" = v1.37.2+rke2r1 ]; then echo "PASS: rke2-upgrade"; exit 0; fi
echo "FAIL: $2: Expected exactly one rke2-upgrade (in prime registry) tag but got 0."; exit 1
`
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := CheckReleaseArtifacts(script, "v1.37.3-rc2+rke2r1", "", time.Minute)
	if err == nil || !strings.Contains(out, "FAIL: v1.37.3-rc2+rke2r1: Expected exactly one rke2-upgrade") {
		t.Errorf("missing artifact not reported: out=%q err=%v", out, err)
	}
	out, err = CheckReleaseArtifacts(script, "v1.37.2+rke2r1", "", time.Minute)
	if err != nil || !strings.Contains(out, "PASS") {
		t.Errorf("published version failed: out=%q err=%v", out, err)
	}
	out, err = CheckReleaseArtifacts(script, "v1.37.2+rke2r1", "slemicro/x86_64", time.Minute)
	if err == nil || !strings.Contains(out, "failed for slemicro/x86_64") {
		t.Errorf("RPM targets not passed to the script: out=%q err=%v", out, err)
	}
}

func TestRPMTargets(t *testing.T) {
	for _, c := range []struct{ product, nodeOS, arch, method, want string }{
		{"rke2", "sles16", "amd64", "", "slemicro/x86_64"}, // archive "137 keep reboot": rpm by default
		{"rke2", "sles16", "arm64", "", "slemicro/aarch64"},
		{"rke2", "sles15", "amd64", "", ""}, // install.sh uses the tarball on SLES 15 by default
		{"rke2", "sles15", "amd64", "rpm", "slemicro/x86_64"},
		{"rke2", "slemicro", "amd64", "rpm", "slemicro/x86_64"},
		{"rke2", "rhel9", "amd64", "", "centos/9/x86_64"},
		{"rke2", "rhel10", "amd64", "", "centos/10/x86_64"},
		{"rke2", "rocky8", "arm64", "", "centos/8/aarch64"},
		{"rke2", "amazon2023", "amd64", "", "centos/8/x86_64"},
		{"rke2", "rhel9", "amd64", "tar", ""},
		{"rke2", "ubuntu", "amd64", "", ""},
		{"k3s", "sles16", "amd64", "", ""},
	} {
		if got := RPMTargets(c.product, c.nodeOS, c.arch, c.method); got != c.want {
			t.Errorf("RPMTargets(%q, %q, %q, %q) = %q, want %q", c.product, c.nodeOS, c.arch, c.method, got, c.want)
		}
	}
}

func TestRunningHelmOperations(t *testing.T) {
	pods := "helm-operation-a=Running=\nhelm-operation-b=Unknown=\nhelm-operation-c=Pending=\n" +
		"helm-operation-d=Succeeded=Completed\nrancher-57b559bfb5-x=Running=\n" +
		// archive 21: helm exited with an error but the sidecar keeps the pod Running ("1/2 Error").
		"helm-operation-mhvf9=Running=Error\n"
	got := runningHelmOperations(pods)
	if want := []string{"helm-operation-a=Running", "helm-operation-c=Pending"}; !reflect.DeepEqual(got, want) {
		t.Errorf("runningHelmOperations = %q, want %q", got, want)
	}
}

// Archive 29: fleet was left pending-install by Rancher's start, so the pre-reboot wait records it and goes on,
// and only a release stuck after the reboot is fatal.
func TestStuckTracker(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 19, 40, 0, 0, time.UTC)
	fleet := "cattle-fleet-system/fleet=pending-install@110.0.4+up0.16.4"
	turtles := "cattle-turtles-system/rancher-turtles=pending-upgrade@110.0.4+up0.27.4"

	before := stuckTracker{tolerate: true}
	for _, at := range []time.Duration{0, 3 * time.Minute, 5 * time.Minute} {
		rest, fatal := before.observe([]string{fleet}, nil, t0.Add(at), "before")
		if fatal != nil || !slices.Equal(rest, []string{fleet}) || before.known != nil {
			t.Fatalf("at %s within the grace: rest=%q fatal=%q known=%q", at, rest, fatal, before.known)
		}
	}
	rest, fatal := before.observe([]string{fleet}, nil, t0.Add(6*time.Minute), "before")
	if fatal != nil || len(rest) != 0 || !slices.Equal(before.known, []string{fleet}) {
		t.Fatalf("past the grace: rest=%q fatal=%q known=%q", rest, fatal, before.known)
	}

	after := stuckTracker{known: before.known}
	if rest, fatal = after.observe([]string{fleet}, nil, t0, "after"); len(rest) != 0 || fatal != nil {
		t.Fatalf("a release stuck before the reboot must not block the check after it: %q %q", rest, fatal)
	}
	after.observe([]string{fleet, turtles}, nil, t0, "after")
	_, fatal = after.observe([]string{fleet, turtles}, nil, t0.Add(6*time.Minute), "after")
	if !slices.Equal(fatal, []string{turtles}) {
		t.Fatalf("a release stuck after the reboot must fail the check, got %q", fatal)
	}
}

func TestStuckReleases(t *testing.T) {
	unsettled := []string{
		"cattle-fleet-system/fleet=pending-upgrade@111.0.1+up0.17.0",
		"cattle-turtles-system/rancher-turtles missing (want v0.26.0)",
		"cattle-system/rancher-scc=failed@1.0.0",
	}
	if got := stuckReleases(unsettled, []string{"helm-operation-a=Running"}); got != nil {
		t.Errorf("a running helm-operation may still finish the release, got %q", got)
	}
	got := stuckReleases(unsettled, nil)
	if want := unsettled[:1]; !reflect.DeepEqual(got, want) {
		t.Errorf("stuckReleases = %q, want %q", got, want)
	}
}

// An unindexed rancher-charts repo is refreshed after chartRepoStall, then at most once per stall (archive 27).
func TestChartRepoRefreshDue(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 22, 50, 0, 0, time.UTC)
	var unindexed, lastRefresh time.Time
	var refreshed []time.Duration
	for at := time.Duration(0); at <= 10*time.Minute; at += 10 * time.Second {
		now := t0.Add(at)
		// The repo gets an index at 8m, after the second refresh.
		if chartRepoRefreshDue(heldFor(&unindexed, at < 8*time.Minute, now), lastRefresh, now) {
			refreshed, lastRefresh = append(refreshed, at), now
		}
	}
	want := []time.Duration{3 * time.Minute, 6 * time.Minute}
	if !slices.Equal(refreshed, want) {
		t.Fatalf("refreshed at %v, want %v", refreshed, want)
	}
	if chartRepoRefreshDue(-1, time.Time{}, t0) {
		t.Fatal("an indexed or unreadable repo must not be refreshed")
	}
}

// After the reboot the clusters showed Active, then Unavailable (archive 28): a flap must restart the hold.
func TestActiveHeld(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 23, 0, 0, 0, time.UTC)
	var since time.Time
	steps := []struct {
		at      time.Duration
		pending []string
		ok      bool
	}{
		{0, nil, false},
		{time.Minute, []string{"day1-custom-1-35: unavailable (error=true transitioning=false) Context canceled"}, false},
		{2 * time.Minute, nil, false},
		{4 * time.Minute, nil, false},
		{5 * time.Minute, nil, true},
	}
	for _, s := range steps {
		if err := activeHeld(s.pending, &since, t0.Add(s.at), 3*time.Minute); (err == nil) != s.ok {
			t.Fatalf("at %s: activeHeld = %v, want ok=%t", s.at, err, s.ok)
		}
	}
	since = time.Time{}
	if err := activeHeld(nil, &since, t0, 0); err != nil {
		t.Fatalf("no hold must pass on the first Active poll: %v", err)
	}
}

// The pre-reboot wait needs the charts idle for a whole period: a chart upgrade in between restarts the clock.
func TestHeldFor(t *testing.T) {
	var since time.Time
	t0 := time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC)
	steps := []struct {
		cond bool
		at   time.Duration
		want time.Duration
	}{
		{true, 0, 0},
		{true, 2 * time.Minute, 2 * time.Minute},
		{false, 3 * time.Minute, -1}, // e.g. rancher-charts synced and an upgrade started
		{true, 4 * time.Minute, 0},
		{true, 7 * time.Minute, 3 * time.Minute},
	}
	for i, s := range steps {
		if got := heldFor(&since, s.cond, t0.Add(s.at)); got != s.want {
			t.Errorf("step %d: heldFor = %s, want %s", i, got, s.want)
		}
	}
}

func TestHostTarget(t *testing.T) {
	targets := []Target{{Version: "v1.38.0-rc3+k3s1"}, {Version: "v1.37.4+k3s1"}}
	if i := HostTarget(targets, "v1.37.4+k3s1"); i != 1 {
		t.Errorf("host in VERSIONS: %d, want 1", i)
	}
	if i := HostTarget(targets[:1], "v1.37.4+k3s1"); i != 0 {
		t.Errorf("host outside VERSIONS must fall back to the first version, got %d", i)
	}
}

func TestParseTargets(t *testing.T) {
	// The JJB default: one version, the host's, with its previous release and no Qase run.
	got, runs, err := ParseTargets("v1.37.3+k3s1", "v1.37.2+k3s1", "", true)
	if err != nil || len(runs) != 0 ||
		!reflect.DeepEqual(got, []Target{{Version: "v1.37.3+k3s1", PreviousVersion: "v1.37.2+k3s1"}}) {
		t.Fatalf("single version = %v, %v, %v", got, runs, err)
	}

	got, runs, err = ParseTargets(" v1.37.3+k3s1, v1.36.7+k3s1,v1.35.11+k3s1", "v1.37.2+k3s1,v1.36.6+k3s1,v1.35.10+k3s1",
		"1168,1167,1166", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[1] != (Target{Version: "v1.36.7+k3s1", PreviousVersion: "v1.36.6+k3s1"}) ||
		!reflect.DeepEqual(runs, []int64{1168, 1167, 1166}) {
		t.Errorf("matrix = %v, runs %v", got, runs)
	}

	// A new minor's RC runs on a Rancher host still on the previous minor, so VERSIONS needn't hold INSTALL_VERSION.
	if got, _, err = ParseTargets("v1.38.0-rc3+k3s1", "v1.37.4+k3s1", "1301", true); err != nil ||
		got[0].Version != "v1.38.0-rc3+k3s1" {
		t.Errorf("new minor on an older host: %v, %v", got, err)
	}

	// Without the import workflow no previous release is needed or kept.
	got, _, err = ParseTargets("v1.37.3+k3s1,v1.36.7+k3s1", "", "", false)
	if err != nil || got[0].PreviousVersion != "" || got[1].PreviousVersion != "" {
		t.Errorf("no import: %v, %v", got, err)
	}

	for name, c := range map[string][3]string{
		"no versions":      {"", "v1.37.2+k3s1", ""},
		"previous missing": {"v1.37.3+k3s1", "", ""},
		"previous count":   {"v1.37.3+k3s1,v1.36.7+k3s1", "v1.37.2+k3s1", ""},
		"run count":        {"v1.37.3+k3s1,v1.36.7+k3s1", "v1.37.2+k3s1,v1.36.6+k3s1", "1168"},
		"two of one minor": {"v1.37.3+k3s1,v1.37.2+k3s1", "v1.37.1+k3s1,v1.37.0+k3s1", ""},
		"not a version":    {"v1.37.3+k3s1,1.36.7", "v1.37.2+k3s1,v1.36.6+k3s1", ""},
		"bad run":          {"v1.37.3+k3s1", "v1.37.2+k3s1", "run-1168"},
	} {
		if _, _, err := ParseTargets(c[0], c[1], c[2], true); err == nil {
			t.Errorf("%s: accepted %q / %q / %q", name, c[0], c[1], c[2])
		}
	}
}

func TestNewTargetsNames(t *testing.T) {
	one := newTargets(&RancherDay1Config{Targets: []Target{{Version: "v1.37.3+rke2r1"}}})
	if one[0].custom != "day1-custom" || one[0].imported != "day1-import" {
		t.Errorf("a single version must keep today's cluster names, got %s / %s", one[0].custom, one[0].imported)
	}
	many := newTargets(&RancherDay1Config{Targets: []Target{{Version: "v1.37.3+rke2r1"}, {Version: "v1.36.7-rc1+rke2r1"}}})
	if many[1].custom != "day1-custom-1-36" || many[1].imported != "day1-import-1-36" {
		t.Errorf("several versions are named by minor, got %s / %s", many[1].custom, many[1].imported)
	}
	if debugLabel(many[1].imported) != "import-1-36" || debugLabel(one[0].custom) != "custom" {
		t.Errorf("debug labels %q %q", debugLabel(many[1].imported), debugLabel(one[0].custom))
	}
	nd := newTargets(&RancherDay1Config{
		Product: "rke2", ResourceName: "agr1372", ProvisionType: ProvisionTypeNodeDriver,
		Targets: []Target{{Version: "v1.37.4-rc4+rke2r1"}, {Version: "v1.36.8+rke2r1"}},
	})
	if nd[0].custom != "agr1372-1374rc4-rke2-prov" || nd[1].custom != "agr1372-1368-rke2-prov" ||
		nd[1].imported != "day1-import-1-36" {
		t.Errorf("node-driver names %s, %s, %s", nd[0].custom, nd[1].custom, nd[1].imported)
	}
}

func TestReadyDownstreamRetriesKubectlErrors(t *testing.T) {
	gomega.RegisterTestingT(t)
	orig := clusterReady
	defer func() { clusterReady = orig }()
	calls := map[string]int{}
	clusterReady = func(id string) (string, error) {
		calls[id]++
		switch {
		case id == "c-flaky" && calls[id] == 1:
			return "", errors.New("connection refused")
		case id == "c-broken":
			return "False", nil
		}

		return "True", nil
	}
	r := &RancherDay1{targets: []*day1Target{
		{custom: "custom-a", customID: "c-flaky", customReady: true},
		{custom: "custom-b", customID: "c-broken", customReady: true},
	}}
	got := r.readyDownstream("before reboot")
	if want := map[string]string{"custom-a": "c-flaky"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("readyDownstream = %v, want %v", got, want)
	}
}

func TestOtherProductList(t *testing.T) {
	// archive 25: Rancher 2.15, k3s cluster on v1.35.11 offered rke2 releases.
	stale := []string{"v1.36.7+rke2r1", "v1.35.11+rke2r1", "v1.35.11+k3s1 (current) (deprecated)", "v1.34.13+rke2r1"}
	if why := otherProductList(stale, "k3s"); !strings.Contains(why, "3 rke2 versions for a k3s cluster") {
		t.Errorf("stale k3s list not detected: %q", why)
	}
	good := []string{"v1.36.8-rc1+k3s1", "v1.36.7+k3s1 (current)"}
	if why := otherProductList(good, "k3s"); why != "" {
		t.Errorf("a k3s list was flagged: %q", why)
	}
	// A list of the right product without the wanted version is a real failure, not a reload case.
	missing := []string{"v1.36.7+k3s1 (current)", "v1.36.6+k3s1"}
	if why := otherProductList(missing, "k3s"); why != "" {
		t.Errorf("a k3s list missing the version must not be retried: %q", why)
	}
	if why := otherProductList([]string{"v1.36.7+k3s1", "v1.36.6+rke2r1 (current)"}, "rke2"); why == "" {
		t.Error("stale rke2 list not detected")
	}
	if why := otherProductList([]string{"v1.36.6+rke2r1 (current)"}, "rke2"); why != "" {
		t.Errorf("only the current version is not stale: %q", why)
	}
}
