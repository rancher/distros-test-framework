package releasebot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A console as the version-bump job prints it (timestamps, colors, the kubeconfig the framework adds).
const bumpConsole = "[2026-11-25T04:38:52.413Z] rke2 version v1.37.2+dev.4b027024 (4b0270244ca6d1a2)\n" +
	"[2026-11-25T04:39:57.678Z] IP Address: 203.0.113.10\n" +
	"[2026-11-25T04:39:57.678Z] Command to Execute: " +
	"sudo grep -h chart-url /var/lib/rancher/rke2/data/*/charts/rke2-canal.yaml\n" +
	"[2026-11-25T04:39:57.678Z] Execution Location: Node\n" +
	"[2026-11-25T04:39:57.678Z] Expected Value: rke2-canal-3.33.101-build20261120.tgz\n" +
	"[2026-11-25T04:40:02.949Z] Command:\n" +
	"[2026-11-25T04:40:02.949Z] sudo grep -h chart-url /var/lib/rancher/rke2/data/*/charts/rke2-canal.yaml\n" +
	"[2026-11-25T04:40:02.949Z] ----------------------\n" +
	"[2026-11-25T04:40:02.949Z] Matched with result:\n" +
	"[2026-11-25T04:40:02.949Z]     helm.cattle.io/chart-url: " +
	"\"https://rke2-charts.rancher.io/assets/rke2-canal/rke2-canal-3.33.101-build20261120.tgz\"\n" +
	"[2026-11-25T04:40:02.949Z] \x1b[37mDEBU\x1b[0m[2026-11-25T04:40:02Z] Version Check: rke2 version v1.37.2\n" +
	"[2026-11-25T04:40:02.949Z] go version go1.26.10\n" +
	"[2026-11-25T04:40:03.000Z] Command to Execute: kubectl get node -o yaml : | grep rancher/hardened-calico\n" +
	"[2026-11-25T04:40:03.000Z] Expected Value: rancher/hardened-calico:v3.33.1-build20261120\n" +
	"[2026-11-25T04:40:05.000Z] Matched with result:\n" +
	"[2026-11-25T04:40:05.000Z] - docker.io/rancher/hardened-calico:v3.33.1-build20261120 on ip-172-31-4-9 (10.0.0.4)\n" +
	"[2026-11-25T04:40:05.000Z] \x1b[32mPASSED!\x1b[0m Test Bump version\n"

func canalValidated() (group *BumpGroup, validated map[string]*BranchResult) {
	target := &BumpTarget{Product: "rke2", Branch: "release-1.37", Version: "4b0270244ca6d1a2", Commit: true}
	target.Checks = []BumpCheck{
		{
			What: "rke2-canal chart 3.33.101-build20261120", Issue: 11921,
			Cmd:      "sudo grep -h chart-url /var/lib/rancher/rke2/data/*/charts/rke2-canal.yaml",
			Expected: "rke2-canal-3.33.101-build20261120.tgz",
		},
		{
			What: "hardened-calico image v3.33.1-build20261120", Issue: 11921,
			Cmd:      "kubectl get node -o yaml : | grep rancher/hardened-calico",
			Expected: "rancher/hardened-calico:v3.33.1-build20261120",
		},
	}
	version, results := ParseBumpConsole(bumpConsole)
	group = &BumpGroup{
		Product: "rke2", Main: BumpIssue{Repo: "rancher/rke2", Number: 11882, Title: "Update Canal"},
		Backports: []*BumpIssue{{Repo: "rancher/rke2", Number: 11921, Branch: "release-1.37"}},
	}

	return group, map[string]*BranchResult{"release-1.37": {
		Target: target, Version: version, NodeOS: "sles15", Arch: "amd64", Results: results,
	}}
}

func TestParseBumpConsole(t *testing.T) {
	version, results := ParseBumpConsole(bumpConsole)
	if version != "rke2 version v1.37.2+dev.4b027024 (4b0270244ca6d1a2)" || len(results) != 2 {
		t.Fatalf("version %q, results %+v", version, results)
	}
	if results[0].Expected != "rke2-canal-3.33.101-build20261120.tgz" || len(results[0].Output) != 1 ||
		!strings.Contains(results[0].Output[0], "rke2-canal-3.33.101-build20261120.tgz") || len(results[1].Output) != 1 {
		t.Fatalf("results %+v", results)
	}
}

// The MD follows the bump template, holds each check's command and output with addresses redacted,
// and its section is what -bumps-post takes, with the backports it validated.
func TestRenderBumpMD(t *testing.T) {
	group, validated := canalValidated()
	md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{group}, validated)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"## Validated on Version", "# release-1.37\n-$ rke2 version v1.37.2+dev.4b027024 (4b0270244ca6d1a2)",
		"sles15, amd64", "(the latest commit of a release branch whose RC does not hold the bump yet)",
		"Confirm the rke2-canal chart is 3.33.101-build20261120.",
		"$ kubectl get node -o yaml | grep rancher/hardened-calico\n",
		"hardened-calico:v3.33.1-build20261120 on <REDACTED_HOST> (<REDACTED_IP>)",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("MD lacks %q:\n%s", want, md)
		}
	}

	sections, parseErr := ParseBumpMD(md)
	if parseErr != nil || len(sections) != 1 || sections[0].Issue != 11882 || sections[0].Repo != "rancher/rke2" ||
		len(sections[0].Backports) != 1 || sections[0].Backports[0] != 11921 ||
		!strings.HasPrefix(sections[0].Body, "## Validated on Version") ||
		strings.Contains(sections[0].Body, "# rancher/rke2#") {
		t.Fatalf("sections %+v, %v", sections, parseErr)
	}

	// Nothing validated for the product: no file.
	if empty, _ := RenderBumpMD("k3s", "2026-11", []*BumpGroup{group}, validated); empty != "" {
		t.Fatalf("an MD with no section: %q", empty)
	}
}

// A file that would show a jenkins link or an address is refused, also after a person edits it.
func TestBumpMDRefusesJenkinsAndAddresses(t *testing.T) {
	for _, bad := range []string{
		"see https://mower.jenkins.qa.rancher.space/job/x/1/",
		"build at /job/distros_qa/job/rke2-tests/job/x/47/",
		"node 203.0.113.10 answered",
		"node ip-172-31-4-9.us-east-2.compute.internal",
		"aws_ami: ami-0abcdef1234567890",
		"curl -sfL https://prime.ribs.rancher.io/rke2/v1.37.2/rke2.linux-amd64.tar.gz",
		"image: stgregistry.suse.com/rancher/hardened-calico:v3.33.1",
		"InternalIP: 2001:db8:abc:1234::5",
		"pod 2001:0db8:0000:0000:0000:ff00:0042:8329",
		"cluster-cidr: fd00:42::/56",
	} {
		if err := CheckBumpMD(bad); !errors.Is(err, ErrBumpMDUnsafe) {
			t.Fatalf("%q passed: %v", bad, err)
		}
		if _, err := ParseBumpMD(bad); !errors.Is(err, ErrBumpMDUnsafe) {
			t.Fatalf("ParseBumpMD(%q): %v", bad, err)
		}
		if err := CheckBumpMD(redact(bad)); err != nil && !strings.Contains(bad, "/job/") {
			t.Fatalf("redact(%q) = %q still shows it: %v", bad, redact(bad), err)
		}
	}

	for _, fine := range []string{
		"rke2 version v1.37.2+rke2r1 (abc1234)", "creationTimestamp: 2026-11-25T04:40:05Z",
		"- docker.io/rancher/hardened-calico:v3.33.1-build20261120", "sha256:4b0270244ca60523102a06b20c85c6a2f9e09f11",
		"$ kubectl get node -o yaml | grep rancher/hardened-calico", "https://rke2-charts.rancher.io/assets/x-1.0.tgz",
	} {
		if err := CheckBumpMD(fine); err != nil {
			t.Fatalf("%q is no private detail: %v", fine, err)
		}
	}
}

// A credential a console printed is redacted in the MD; a file still showing one is refused without
// quoting it.
func TestBumpMDRefusesCredentials(t *testing.T) {
	for _, secret := range []string{
		"https://qa:hunter2-long@registry.example.com/v2/",
		"K10" + strings.Repeat("ab", 32) + "::server:0123456789abcdef",
		"join with abcdef.0123456789abcdef",
		"AKIA" + "ABCDEFGHIJKLMNOP",
		"ghp_" + strings.Repeat("A1b2", 9),
		"```yaml\nselinux: true\ntoken: s3cr3t\n```",
		"```yaml\nagent-token: x9y8\n```",
		"```yaml\netcd-s3-secret-key: abc\n```",
	} {
		err := CheckBumpMD("$ curl -sfL https://get.k3s.io\n" + secret)
		if !errors.Is(err, ErrBumpMDUnsafe) || strings.Contains(err.Error(), secret) {
			t.Fatalf("%q: %v", secret, err)
		}
		if red := redact(secret); CheckBumpMD(red) != nil || !strings.Contains(red, "<REDACTED_CREDENTIAL>") {
			t.Fatalf("redact(%q) = %q", secret, red)
		}
	}

	flags := "```yaml\nsecrets-encryption: true\nsecrets-encryption-provider: secretbox\n" +
		"token-file: /etc/rancher/k3s/token\nselinux: true\nkubelet-arg:\n" +
		"  - \"image-credential-provider-config=/etc/x.yaml\"\n" +
		"  - [\"image-credential-provider-bin-dir=/opt/bin\"]\n" +
		"pod-security-admission-config-file: /etc/rancher/rke2/custom-psa.yaml\nwrite-kubeconfig-mode: \"0644\"\n```"
	if CheckBumpMD(flags) != nil || redact(flags) != flags {
		t.Fatalf("plain server flags changed: %q", redact(flags))
	}
}

// The whole MD is redacted, the command and the output alike, keeping the text around each detail.
func TestRenderBumpMDRedactsEverywhere(t *testing.T) {
	group, validated := canalValidated()
	r := validated["release-1.37"]
	r.Target.Checks[0].Cmd = "sudo grep -h stgregistry.suse.com /etc/rancher/rke2/registries.yaml"
	r.Results[0].Cmd = r.Target.Checks[0].Cmd
	r.Results[0].Output = append(r.Results[0].Output, "ami-0abcdef1234567890 fd00:42::1 https://prime.ribs.rancher.io/x.tgz")

	md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{group}, validated)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"$ sudo grep -h <REDACTED_REGISTRY> /etc/rancher/rke2/registries.yaml",
		"<REDACTED_AMI> <REDACTED_IP> <REDACTED_PRIME_ARTIFACT_URL>",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("MD lacks %q:\n%s", want, md)
		}
	}
}

// fakePoster records what was posted ("repo#n: first line") and fails the first call when failOnce is
// set; open are the open backports GitHub knows of, pulls the numbers that are pull requests.
type fakePoster struct {
	comments []string
	bodies   map[string]string
	closed   []int
	open     []int
	pulls    map[int]bool
	issues   map[int]string
	failOnce bool
	// parent: the main issue a backport names when issues has no body for it
	parent int
	board  []projectIssue
	// lostReply: the comment is created but its reply never arrives
	lostReply bool
}

func (f *fakePoster) OpenBackports(context.Context, string, int) ([]int, error) {
	return f.open, nil
}

func (*fakePoster) ClosingIssue(context.Context, string, int) (int, error) {
	return 0, nil
}

func (f *fakePoster) IssueRef(_ context.Context, _ string, n int) (title, body string, pull bool, err error) {
	body, ok := f.issues[n]
	if !ok && f.parent != 0 && n != f.parent {
		body = fmt.Sprintf("Backport for #%d", f.parent)
	}

	return "", body, f.pulls[n], nil
}

func (f *fakePoster) ToTestIssues(context.Context, string, int) ([]projectIssue, error) {
	return f.board, nil
}

func (f *fakePoster) FindComment(_ context.Context, repo string, issue int, marker string) (string, error) {
	for url, body := range f.bodies {
		if strings.HasPrefix(url, fmt.Sprintf("https://github.com/%s/issues/%d#", repo, issue)) &&
			strings.Contains(body, marker) {
			return url, nil
		}
	}

	return "", nil
}

func (f *fakePoster) Comment(_ context.Context, repo string, issue int, body string) (string, error) {
	if f.failOnce {
		f.failOnce = false
		return "", errors.New("github is down")
	}
	f.comments = append(f.comments, fmt.Sprintf("%s#%d: %s", repo, issue, strings.SplitN(body, "\n", 2)[0]))
	url := fmt.Sprintf("https://github.com/%s/issues/%d#issuecomment-%d", repo, issue, len(f.comments))
	if f.bodies == nil {
		f.bodies = map[string]string{}
	}
	f.bodies[url] = body
	if f.lostReply {
		f.lostReply = false
		return "", errors.New("reply lost")
	}

	return url, nil
}

func (f *fakePoster) CloseIssue(_ context.Context, _ string, issue int) error {
	f.closed = append(f.closed, issue)
	return nil
}

func postTestReport(ctx context.Context, gh bumpPoster, file string, closeIssues bool, log logFunc) error {
	approved, err := os.ReadFile(file)
	if err != nil {
		return err
	}

	return postBumpMD(ctx, gh, file, approved, closeIssues, log)
}

func TestPostRejectsChangedReport(t *testing.T) {
	group, validated := canalValidated()
	md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{group}, validated)
	if err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(t.TempDir(), "report.md")
	edited := strings.ReplaceAll(md, "11882", "11883")
	if err = os.WriteFile(file, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}

	gh := &fakePoster{}
	err = postBumpMD(testContext(t), gh, file, []byte(md), true, func(string, string, ...any) {})
	if err == nil || !strings.Contains(err.Error(), "changed") || len(gh.comments)+len(gh.closed) != 0 {
		t.Fatalf("changed report: %v, comments %q, closed %v", err, gh.comments, gh.closed)
	}
}

// The section goes on the main issue, a link on each backport, and closing only when asked; a run
// that failed half-way is carried on, never posting twice.
func TestPostBumpMD(t *testing.T) {
	group, validated := canalValidated()
	md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{group}, validated)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "rke2-bumps-release-2026-11.md")
	if err = os.WriteFile(file, []byte(md), 0o600); err != nil {
		t.Fatal(err)
	}

	gh := &fakePoster{failOnce: true, parent: 11882}
	if err = postTestReport(testContext(t), gh, file, true, func(string, string, ...any) {}); err == nil {
		t.Fatal("the failed comment was not reported")
	}
	if err = postTestReport(testContext(t), gh, file, true, func(string, string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if len(gh.comments) != 2 || gh.comments[0] != "rancher/rke2#11882: ## Validated on Version" ||
		gh.comments[1] != "rancher/rke2#11921: Validated here: "+
			"https://github.com/rancher/rke2/issues/11882#issuecomment-1" ||
		len(gh.closed) != 2 || gh.closed[0] != 11921 || gh.closed[1] != 11882 {
		t.Fatalf("comments %q, closed %v", gh.comments, gh.closed)
	}

	// Posted already: a third run does nothing again.
	err = postTestReport(testContext(t), gh, file, true, func(string, string, ...any) {})
	if err != nil || len(gh.comments) != 2 {
		t.Fatalf("a rerun posted again: %v %q", err, gh.comments)
	}
}

// A later run of the month validates a new backport (its 1.36 job still failing): the main issue gets
// the new results, the new backport links to them, and the main issue stays open.
func TestPostBumpMDAgainInTheMonth(t *testing.T) {
	group, validated := canalValidated()
	file := filepath.Join(t.TempDir(), "rke2-bumps-release-2026-11.md")
	gh := &fakePoster{parent: 11882}
	post := func() {
		t.Helper()
		md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{group}, validated)
		if err == nil {
			err = os.WriteFile(file, []byte(md), 0o600)
		}
		if err == nil {
			err = postTestReport(testContext(t), gh, file, false, func(string, string, ...any) {})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	post()

	group.Backports = append(group.Backports,
		&BumpIssue{Repo: "rancher/rke2", Number: 11922, Branch: "release-1.37"},
		&BumpIssue{Repo: "rancher/rke2", Number: 11923, Branch: "release-1.36"})
	validated["release-1.37"].Target.Checks = append(validated["release-1.37"].Target.Checks,
		BumpCheck{
			What: "rke2-canal chart 3.33.101-build20261120", Issue: 11922,
			Cmd:      "sudo grep -h chart-url /var/lib/rancher/rke2/data/*/charts/rke2-canal.yaml",
			Expected: "rke2-canal-3.33.101-build20261120.tgz",
		})
	post()

	md, _ := os.ReadFile(file)
	if !strings.Contains(string(md), "backports=11921,11922 open=11923 commit=11921,11922 -->") {
		t.Fatalf("section header:\n%s", md)
	}
	if len(gh.comments) != 4 || gh.comments[2] != "rancher/rke2#11882: ## Validated on Version" ||
		gh.comments[3] != "rancher/rke2#11922: Validated here: "+
			"https://github.com/rancher/rke2/issues/11882#issuecomment-3" {
		t.Fatalf("comments %q", gh.comments)
	}
}

// Closing: the main issue only once none of its backports is open.
func TestPostBumpMDKeepsMainOpen(t *testing.T) {
	file := filepath.Join(t.TempDir(), "open.md")
	section := "<!-- bump-section rancher/rke2#1 backports=2 open=3 -->\nok\n" + sectionEnd + "\n"
	if err := os.WriteFile(file, []byte(section), 0o600); err != nil {
		t.Fatal(err)
	}

	gh := &fakePoster{parent: 1}
	if err := postTestReport(testContext(t), gh, file, true, func(string, string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if len(gh.closed) != 1 || gh.closed[0] != 2 {
		t.Fatalf("closed %v: the main issue has an open backport", gh.closed)
	}

	// Every backport of the board validated, but GitHub knows one more (still in progress): it stays open.
	offBoard := filepath.Join(t.TempDir(), "off-board.md")
	if err := os.WriteFile(offBoard, []byte(strings.Replace(section, " open=3 ", " open= ", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	gh = &fakePoster{open: []int{2, 4}, parent: 1}
	if err := postTestReport(testContext(t), gh, offBoard, true, func(string, string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if len(gh.closed) != 1 || gh.closed[0] != 2 {
		t.Fatalf("closed %v: #4 is open and not on the board", gh.closed)
	}
}

// A passed job whose console lacks the version line or a check's own output is no evidence; two checks
// expecting one value each need their own block (two Cilium images share a tag).
func TestMissingEvidence(t *testing.T) {
	_, validated := canalValidated()
	r := validated["release-1.37"]
	if why := missingEvidence(r.Target.Checks, r.Version, r.Results); why != "" {
		t.Fatalf("complete console: %q", why)
	}
	if why := missingEvidence(r.Target.Checks, "", r.Results); why != "no version line" {
		t.Fatalf("no version line: %q", why)
	}

	before, _, _ := strings.Cut(bumpConsole, "[2026-11-25T04:40:05.000Z] Matched")
	_, cut := ParseBumpConsole(before)
	if why := missingEvidence(r.Target.Checks, r.Version, cut); !strings.HasPrefix(why, "no output for hardened-calico") {
		t.Fatalf("console without the image's output: %q", why)
	}

	relay := BumpCheck{What: "hubble-relay image v1.20.5 in rke2-cilium values", Cmd: "grep relay", Expected: "v1.20.5"}
	envoy := BumpCheck{What: "envoy image v1.20.5 in rke2-cilium values", Cmd: "grep envoy", Expected: "v1.20.5"}
	_, results := ParseBumpConsole("Command to Execute: grep relay\nExpected Value: v1.20.5\nMatched with result:\n" +
		"  tag: v1.20.5\n\nCommand to Execute: grep envoy\nExpected Value: v1.20.5\n")
	if got := resultFor(results, &relay); len(got.Output) != 1 || got.Cmd != "grep relay" {
		t.Fatalf("relay's block: %+v", got)
	}
	if why := missingEvidence([]BumpCheck{relay, envoy}, "rke2 version v1", results); why != "no output for "+envoy.What {
		t.Fatalf("envoy took relay's output: %q", why)
	}
}

// Compare full build URLs even when two captains run the same job.
func TestBusyLimit(t *testing.T) {
	ours := func(n int) string { return fmt.Sprintf("https://mower/job/qa/job/rke2-version-bump/%d/", n) }
	other := "https://mower/job/qa/job/rke2-validate/9/"
	limitWith := func(builds ...string) BuildLimit {
		return ControllerLimit(func(context.Context) ([]string, error) { return builds, nil }, nil, 4, 0, time.Hour)
	}

	calls := 0
	builds := []string{ours(1), ours(2)}
	active := []string{ours(1), strings.TrimSuffix(ours(2), "/")}
	limit := ControllerLimit(func(context.Context) ([]string, error) { calls++; return builds, nil }, nil, 4, 0, time.Hour)
	if got := limit("mower", 6, active); got != 6 || calls != 1 {
		t.Fatalf("only our 2 builds run: limit %d, calls %d", got, calls)
	}
	builds = append(builds, other)
	if got := limit("mower", 6, active); got != 6 || calls != 1 {
		t.Fatalf("cached for the ttl: limit %d, calls %d", got, calls)
	}

	if got := limitWith(ours(1), other)("mower", 6, active); got != 4 {
		t.Fatalf("one of our 2 is still queued and another build runs: limit %d", got)
	}
	if got := limitWith(ours(1), ours(2), ours(3))("mower", 6, active); got != 4 {
		t.Fatalf("someone else runs our job: limit %d", got)
	}
	down := func(context.Context) ([]string, error) { return nil, errors.New("down") }
	unknown := ControllerLimit(down, nil, 4, 0, time.Hour)
	if got := unknown("mower", 6, nil); got != 4 {
		t.Fatalf("an unreadable count: limit %d", got)
	}
}

// ControllerLimit goes up to idle only while no other build runs (a person's included), and down to busy
// while another bot's build runs; an unreadable list is never idle.
func TestControllerLimitIdle(t *testing.T) {
	ours := "https://mower/job/qa/job/rke2-validate/1/"
	person := "https://mower/job/qa/job/someone-else/7/"
	list := func(builds ...string) func(context.Context) ([]string, error) {
		return func(context.Context) ([]string, error) { return builds, nil }
	}
	down := func(context.Context) ([]string, error) { return nil, errors.New("down") }

	cases := []struct {
		name     string
		bot, all func(context.Context) ([]string, error)
		want     int
	}{
		{"only ours run", list(ours), list(ours), 10},
		{"a person's build runs", list(ours), list(ours, person), 6},
		{"another bot's build runs", list(ours, person), list(ours, person), 4},
		{"all builds unreadable", list(ours), down, 6},
		{"bot builds unreadable", down, list(ours), 4},
	}
	for _, c := range cases {
		limit := ControllerLimit(c.bot, c.all, 4, 10, time.Hour)
		if got := limit("mower", 6, []string{ours}); got != c.want {
			t.Fatalf("%s: limit %d, want %d", c.name, got, c.want)
		}
	}
	if got := ControllerLimit(list(), list(), 4, 0, time.Hour)("mower", 6, nil); got != 6 {
		t.Fatalf("no idle limit configured: limit %d, want 6", got)
	}
}

// Scheduler.LimitFor may also raise the controller above MaxConcurrent (an idle controller).
func TestSchedulerLimitForRaises(t *testing.T) {
	b := &scriptBuilder{}
	jobs := []JenkinsJob{
		{Name: "a", Controller: "mower", Path: "a", Phase: 1},
		{Name: "b", Controller: "mower", Path: "b", Phase: 1},
		{Name: "c", Controller: "mower", Path: "c", Phase: 1},
	}
	s := &Scheduler{
		Builders: map[string]Builder{"mower": b}, Limits: map[string]Limits{"mower": {MaxConcurrent: 1}},
		Poll: time.Millisecond, LimitFor: func(string, int, []string) int { return 3 },
	}

	out := s.Run(testContext(t), jobs)
	if len(out) != 3 || b.peak != 3 {
		t.Fatalf("outcomes %d, peak %d (want 3)", len(out), b.peak)
	}
}

// Scheduler.LimitFor caps the controller below MaxConcurrent: with a limit of 1, jobs run one at a time.
func TestSchedulerLimitFor(t *testing.T) {
	b := &scriptBuilder{}
	jobs := []JenkinsJob{
		{Name: "a", Controller: "mower", Path: "a", Phase: 1},
		{Name: "b", Controller: "mower", Path: "b", Phase: 1},
		{Name: "c", Controller: "mower", Path: "c", Phase: 1},
	}
	s := &Scheduler{
		Builders: map[string]Builder{"mower": b}, Limits: map[string]Limits{"mower": {MaxConcurrent: 3}},
		Poll: time.Millisecond, LimitFor: func(string, int, []string) int { return 1 },
	}

	out := s.Run(testContext(t), jobs)
	if len(out) != 3 || b.peak != 1 {
		t.Fatalf("outcomes %d, peak %d (want 1)", len(out), b.peak)
	}
}

// Two jobs on one branch (the canal install and the other): each issue is reported from the job that
// validated it, with that job's cluster.
func TestRenderBumpMDTwoJobsOnABranch(t *testing.T) {
	canal, validated := canalValidated()
	validated["rke2-bumps-137-canal"] = validated["release-1.37"]
	delete(validated, "release-1.37")
	validated["rke2-bumps-137-canal"].Target.JobName = "canal"

	gateway := &BumpGroup{
		Product: "rke2", Main: BumpIssue{Repo: "rancher/rke2", Number: 11722, Title: "Bump gateway-api"},
		Backports: []*BumpIssue{{Repo: "rancher/rke2", Number: 11742, Branch: "release-1.37"}},
	}
	generic := &BumpTarget{
		Product: "rke2", Branch: "release-1.37", Version: "v1.37.2-rc1+rke2r1",
		Checks: []BumpCheck{{
			What: "rke2-gateway-api-crd chart 1.7.1", Issue: 11742,
			Cmd:      "sudo grep -h chart-url /var/lib/rancher/rke2/data/*/charts/rke2-gateway-api-crd.yaml",
			Expected: "rke2-gateway-api-crd-1.7.1.tgz",
		}},
	}
	nodes, flags := clusterConfig("server_flags = \"profile: cis\\nselinux: true\\ncni: cilium\"\n" +
		"nodes = [\n  {\n    count = 1\n    role  = [\"etcd\", \"cp\", \"worker\"]\n  }\n]\n")
	validated["rke2-bumps-137"] = &BranchResult{
		Target: generic, NodeOS: "rhel9", Arch: "amd64", Nodes: nodes,
		Flags: flags, Version: "rke2 version v1.37.2-rc1+rke2r1 (1234abcd)", Results: []BumpResult{{
			Cmd: generic.Checks[0].Cmd, Expected: "rke2-gateway-api-crd-1.7.1.tgz",
			Output: []string{"chart-url: rke2-gateway-api-crd-1.7.1.tgz"},
		}},
	}

	md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{canal, gateway}, validated)
	if err != nil {
		t.Fatal(err)
	}
	sections, _ := ParseBumpMD(md)
	if len(sections) != 2 {
		t.Fatalf("sections %+v:\n%s", sections, md)
	}
	if !strings.Contains(sections[0].Body, "rke2-canal-3.33.101") || strings.Contains(sections[0].Body, "gateway") ||
		!strings.Contains(sections[1].Body, "rke2-gateway-api-crd-1.7.1.tgz") ||
		!strings.Contains(sections[1].Body,
			"1 node: etcd, cp, worker\n\n```yaml\nprofile: cis\nselinux: true\ncni: cilium\n```") ||
		!strings.Contains(sections[1].Body, "rhel9, amd64") {
		t.Fatalf("MD:\n%s", md)
	}
}

// A values check's step says what it proves: the chart carries the image.
func TestSectionWhatsOfAValuesCheck(t *testing.T) {
	bp := &BumpIssue{Number: 1, Branch: "release-1.37"}
	r := &BranchResult{Target: &BumpTarget{Branch: "release-1.37", Checks: []BumpCheck{
		{What: "hardened-addon-resizer image 1.8.24 in rke2-metrics-server values", Issue: 1},
		{What: "hardened-k8s-metrics-server image v0.9.1", Issue: 1},
	}}}
	got := sectionWhats([]*BumpIssue{bp}, map[string]*BranchResult{"x": r})
	if len(got) != 2 || got[0] != "the rke2-metrics-server values carry the hardened-addon-resizer image 1.8.24" ||
		got[1] != "the hardened-k8s-metrics-server image is v0.9.1" {
		t.Fatalf("steps %q", got)
	}
}

// A version a later change replaced says so once, with what replaced it on each branch.
func TestSectionWhatsOfAReplacedVersion(t *testing.T) {
	checks := func(branch, by string) *BranchResult {
		return &BranchResult{Target: &BumpTarget{Branch: branch, Checks: []BumpCheck{
			{What: "rke2-canal chart 3.33.103", Issue: 1, Replaced: "3.33.101", ReplacedBy: by},
			{What: "hardened-calico image v3.33.1", Issue: 1},
		}}}
	}
	done := []*BumpIssue{{Number: 1, Branch: "release-1.34"}, {Number: 1, Branch: "release-1.35"}}
	got := sectionWhats(done, map[string]*BranchResult{
		"a": checks("release-1.34", "rancher/rke2#11949"), "b": checks("release-1.35", ""),
	})
	if len(got) != 2 || got[0] != "the rke2-canal chart is 3.33.103, newer than this issue's 3.33.101 (bumped again "+
		"by rancher/rke2#11949 on release-1.34, a later commit on release-1.35)" ||
		got[1] != "the hardened-calico image is v3.33.1" {
		t.Fatalf("steps %q", got)
	}
}

// Two checks of one command (k3s traefik.yaml: traefik and traefik-crd) show their block once.
func TestRenderBumpMDOneBlockPerCommand(t *testing.T) {
	cmd := "sudo grep -h static/charts/ /var/lib/rancher/k3s/server/manifests/traefik.yaml"
	out := []string{"chart: traefik-crd-40.1.8.tgz", "  chart: traefik-40.1.8.tgz"}
	target := &BumpTarget{Product: "k3s", Branch: "release-1.36", Version: "55d0a922", Checks: []BumpCheck{
		{What: "traefik-crd chart 40.1.8", Cmd: cmd, Expected: "traefik-crd-40.1.8.tgz", Issue: 2},
		{What: "traefik chart 40.1.8", Cmd: cmd, Expected: "traefik-40.1.8.tgz", Issue: 2},
	}}
	group := &BumpGroup{
		Product: "k3s", Main: BumpIssue{Repo: "k3s-io/k3s", Number: 1, Title: "Bump traefik"},
		Backports: []*BumpIssue{{Repo: "k3s-io/k3s", Number: 2, Branch: "release-1.36"}},
	}
	validated := map[string]*BranchResult{"k3s-bumps-136": {
		Target: target, Version: "k3s version v1.36.6 (55d0a922)",
		Results: []BumpResult{
			{Cmd: cmd, Expected: "traefik-crd-40.1.8.tgz", Output: out},
			{Cmd: cmd, Expected: "traefik-40.1.8.tgz", Output: out},
		},
	}}

	md, err := RenderBumpMD("k3s", "2026-11", []*BumpGroup{group}, validated)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(md, "$ "+cmd); n != 1 {
		t.Fatalf("command shown %d times:\n%s", n, md)
	}
}

// The job's cluster check (its Validate Nodes and Validate Pods rows) goes under each branch, with its
// commands, a step, and the node names and addresses redacted.
func TestRenderBumpMDShowsClusterHealth(t *testing.T) {
	console := "[2026-11-25T17:06:34.139Z] \x1b[36mINFO\x1b[0m[2026-11-25T17:06:33Z] \n" +
		"[2026-11-25T17:06:34.139Z] Cluster nodes:                             \n" +
		"[2026-11-25T17:06:34.139Z] ip-172-31-30-45   Ready   control-plane,etcd   54s   v1.36.6+k3s-55d0a922" +
		"   172.31.30.45\n" +
		"[2026-11-25T17:06:34.139Z] \n" +
		"[2026-11-25T17:06:34.139Z] PASSED! Version Bump Template Upgrade: Validate Nodes\n" +
		"[2026-11-25T17:06:34.399Z] Cluster pods:                              \n" +
		"[2026-11-25T17:06:34.399Z] kube-system   coredns-967bdb7cf-cz2pl   1/1   Running     0     49s   10.42.0.5\n" +
		"[2026-11-25T17:06:34.399Z] kube-system   helm-install-traefik-5h9l9   0/1   Completed   0     49s   10.42.0.6\n" +
		"[2026-11-25T17:06:34.400Z] \n" +
		"[2026-11-25T17:06:34.400Z] Cluster nodes:                             \n" +
		"[2026-11-25T17:06:34.400Z] a later listing is not the job's check\n"
	nodes, pods := ParseClusterHealth(console)
	if len(nodes) != 1 || len(pods) != 2 || !strings.HasPrefix(pods[1], "kube-system   helm-install-traefik") {
		t.Fatalf("nodes %q, pods %q", nodes, pods)
	}

	group, validated := canalValidated()
	validated["release-1.37"].ClusterNodes, validated["release-1.37"].ClusterPods = nodes, pods
	md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{group}, validated)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"4. Verify cluster health: list the cluster's nodes and pods.",
		"$ kubectl get nodes -o wide --no-headers\n<REDACTED_HOST>   Ready   control-plane,etcd",
		"$ kubectl get pods -o wide --no-headers -A\nkube-system   coredns-967bdb7cf-cz2pl   1/1   Running",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("MD lacks %q:\n%s", want, md)
		}
	}
}

// A node name that is not an ip-… hostname is redacted wherever it shows: the nodes, the pods' NODE
// column and a static pod's name.
func TestRenderBumpMDRedactsNodeNames(t *testing.T) {
	group, validated := canalValidated()
	r := validated["release-1.37"]
	r.ClusterNodes = []string{"qa-master-01   Ready   control-plane,etcd,master"}
	r.ClusterPods = []string{"kube-system   etcd-qa-master-01   1/1   Running   0   5m   qa-master-01   <none>"}

	md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{group}, validated)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(md, "qa-master") || !strings.Contains(md, "kube-system   etcd-<REDACTED_HOST>   1/1") ||
		!strings.Contains(md, "\n<REDACTED_HOST>   Ready") {
		t.Fatalf("node names left in the MD:\n%s", md)
	}
}

// A second bump run of the month gets a new MD name: the earlier one (maybe not posted, maybe edited)
// stays as it was.
func TestWriteBumpMDsKeepsEarlierMD(t *testing.T) {
	group, validated := canalValidated()
	plan := &BumpPlan{Month: "2026-11", Groups: []*BumpGroup{group}}
	dir := t.TempDir()
	first, err := WriteBumpMDs(dir, plan, map[string]map[string]*BranchResult{"rke2": validated})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(first[0], []byte("edited by hand"), 0o600); err != nil {
		t.Fatal(err)
	}

	second, err := WriteBumpMDs(dir, plan, map[string]map[string]*BranchResult{"rke2": validated})
	if err != nil || len(second) != 1 || !strings.HasSuffix(second[0], "rke2-bumps-release-2026-11-2.md") {
		t.Fatalf("second MD %v, %v", second, err)
	}
	if kept, _ := os.ReadFile(first[0]); string(kept) != "edited by hand" {
		t.Fatalf("the first MD was overwritten: %q", kept)
	}
}

// A section naming a pull request is refused before anything is posted or closed; one validated on
// a commit build says so in its header.
func TestPostBumpMDChecksIssuesFirst(t *testing.T) {
	group, validated := canalValidated()
	md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{group}, validated)
	if err != nil {
		t.Fatal(err)
	}
	sections, _ := ParseBumpMD(md)
	if len(sections) != 1 || !slices.Equal(sections[0].Commit, []int{11921}) {
		t.Fatalf("commit-only backports: %+v", sections)
	}

	file := filepath.Join(t.TempDir(), "rke2.md")
	if err = os.WriteFile(file, []byte(md), 0o600); err != nil {
		t.Fatal(err)
	}
	gh := &fakePoster{pulls: map[int]bool{11921: true}}
	if err = postTestReport(testContext(t), gh, file, true, func(string, string, ...any) {}); err == nil ||
		!strings.Contains(err.Error(), "#11921 is a pull request") || len(gh.comments)+len(gh.closed) != 0 {
		t.Fatalf("posted next to a pull request: %v, comments %q, closed %v", err, gh.comments, gh.closed)
	}
}

// A comment GitHub created but whose reply was lost is found by its marker, not posted again; a second
// -bumps-post of the same file waits for the first one's lock.
func TestPostBumpMDNeverPostsTwice(t *testing.T) {
	group, validated := canalValidated()
	md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{group}, validated)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "rke2.md")
	if err = os.WriteFile(file, []byte(md), 0o600); err != nil {
		t.Fatal(err)
	}

	gh := &fakePoster{lostReply: true, parent: 11882}
	if err = postTestReport(testContext(t), gh, file, false, func(string, string, ...any) {}); err == nil {
		t.Fatal("the lost reply was not reported")
	}
	if err = postTestReport(testContext(t), gh, file, false, func(string, string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if len(gh.comments) != 2 || !strings.HasPrefix(gh.comments[1], "rancher/rke2#11921: Validated here: ") {
		t.Fatalf("comments %q", gh.comments)
	}

	release, lockErr := AcquireInstanceLock(file + ".lock")
	if lockErr != nil {
		t.Fatal(lockErr)
	}
	defer release()
	if err = postTestReport(testContext(t), &fakePoster{}, file, false, func(string, string, ...any) {}); err == nil {
		t.Fatal("a second post ran next to the first one")
	}
}

// One job runs the checks of several issues (Cilium, gateway-api, metrics-server on the RKE2 job): each
// issue's section shows only its own checks and steps.
func TestRenderBumpMDOneJobManyIssues(t *testing.T) {
	canal, validated := canalValidated()
	r := validated["release-1.37"]
	gateway := BumpCheck{
		What: "rke2-gateway-api-crd chart 1.7.1", Issue: 11742,
		Cmd:      "sudo grep -h chart-url /var/lib/rancher/rke2/data/*/charts/rke2-gateway-api-crd.yaml",
		Expected: "rke2-gateway-api-crd-1.7.1.tgz",
	}
	r.Target.Checks = append(r.Target.Checks, gateway)
	r.Results = append(r.Results, BumpResult{
		Cmd: gateway.Cmd, Expected: gateway.Expected,
		Output: []string{"chart-url: rke2-gateway-api-crd-1.7.1.tgz"},
	})
	gatewayGroup := &BumpGroup{
		Product: "rke2", Main: BumpIssue{Repo: "rancher/rke2", Number: 11722, Title: "Bump gateway"},
		Backports: []*BumpIssue{{Repo: "rancher/rke2", Number: 11742, Branch: "release-1.37"}},
	}

	md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{canal, gatewayGroup}, validated)
	if err != nil {
		t.Fatal(err)
	}
	sections, _ := ParseBumpMD(md)
	if len(sections) != 2 {
		t.Fatalf("sections %+v:\n%s", sections, md)
	}
	if canalBody := sections[0].Body; !strings.Contains(canalBody, "rke2-canal-3.33.101") ||
		strings.Contains(canalBody, "gateway") {
		t.Fatalf("the canal section shows another issue's checks:\n%s", canalBody)
	}
	if gatewayBody := sections[1].Body; !strings.Contains(gatewayBody, "rke2-gateway-api-crd-1.7.1.tgz") ||
		strings.Contains(gatewayBody, "canal") || strings.Contains(gatewayBody, "calico") {
		t.Fatalf("the gateway section shows another issue's checks:\n%s", gatewayBody)
	}
}

func TestQueuedJobCannotHideAnotherCaptain(t *testing.T) {
	b := &resumeBuilder{triggers: map[string]int{}}
	s := resumed(b, nil)
	s.Capacity = &Capacity{}
	s.Limits["mower"] = Limits{MaxConcurrent: 6}
	list := func(context.Context) ([]string, error) {
		return []string{"https://mower/job/smoke/123/"}, nil
	}
	s.LimitFor = ControllerLimit(list, list, 4, 10, time.Hour)

	jobs := runOf("v1", 9)
	st := s.newRunState(testContext(t), jobs)
	defer st.end()
	rec := JobRecord{Job: resumeJobs()[0], State: jobQueued, QueueURL: "q/smoke"}
	s.seed(st, []JobRecord{rec}, time.Now())
	s.startWhatFits(testContext(t), st)
	if got := s.Capacity.InUse("mower"); got != 4 {
		t.Fatalf("slots in use: %d, want 4 including our queued job", got)
	}
}

func TestImageEvidenceRequiresExactTag(t *testing.T) {
	checks, _ := imageChecks("+docker.io/rancher/foo:v1.2.3", []string{"foo"})
	if len(checks) != 1 {
		t.Fatal(checks)
	}
	values := BumpCheck{What: "foo image v1.2.3 in foo values", Cmd: "grep foo", Expected: "v1.2.3"}
	for _, check := range []BumpCheck{checks[0], values} {
		for _, suffix := range []string{"-rc1", "0", ".1", "-build", "_extra", ""} {
			line := "- docker.io/" + check.Expected + suffix
			if check.Expected == "v1.2.3" {
				line = "  tag: \"" + check.Expected + suffix + "\""
			}
			results := []BumpResult{{Cmd: check.Cmd, Expected: check.Expected, Output: []string{line}}}
			missing := missingEvidence([]BumpCheck{check}, "v1", results)
			if (missing == "") != (suffix == "") {
				t.Errorf("%q: missing %q", line, missing)
			}
		}
	}
}

func TestPostRejectsStaleParent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "report.md")
	section := "<!-- bump-section rancher/rke2#30 backports=11 open= -->\nok\n" + sectionEnd + "\n"
	if err := os.WriteFile(file, []byte(section), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, body := range []string{
		"Related #30. Backport for #10", "[Backport #30](https://github.com/other/project/issues/30)", "#10 or #30",
	} {
		gh := &fakePoster{issues: map[int]string{11: body}}
		err := postTestReport(testContext(t), gh, file, true, func(string, string, ...any) {})
		if err == nil || len(gh.comments)+len(gh.closed) != 0 {
			t.Fatalf("body %q: err %v, comments %v, closed %v", body, err, gh.comments, gh.closed)
		}
	}
}

func TestPostKeepsMainOpenForUnresolvedBackport(t *testing.T) {
	group, validated := canalValidated()
	group.Unresolved = []int{11999}
	md, err := RenderBumpMD("rke2", "2026-11", []*BumpGroup{group}, validated)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "report.md")
	if err = os.WriteFile(file, []byte(md), 0o600); err != nil {
		t.Fatal(err)
	}

	gh := &fakePoster{parent: 11882}
	if err = postTestReport(testContext(t), gh, file, true, func(string, string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(gh.closed, group.Main.Number) {
		t.Fatalf("closed %v while #11999 may still be its backport", gh.closed)
	}
}

// planGitHub is the plan fixture's GitHub, where PR #50 closes no issue. lookupFails fails one backport
// lookup after #11 closes, as a transient error would.
type planGitHub struct {
	*fakeBumpSource
	lookupFails bool
}

var errLookup = errors.New("backport lookup failed")

func (g planGitHub) ClosingIssue(ctx context.Context, repo string, pull int) (int, error) {
	if pull == 50 {
		return 0, nil
	}

	return g.fakeBumpSource.ClosingIssue(ctx, repo, pull)
}

// planPoster posts to planGitHub; closed issues leave its backport lists. notToTest are left out of
// the To Test column, boardErr fails reading it.
type planPoster struct {
	*fakePoster
	gh        *planGitHub
	notToTest []int
	boardErr  error
}

func (p *planPoster) IssueRef(ctx context.Context, repo string, n int) (title, body string, pull bool, err error) {
	return p.gh.IssueRef(ctx, repo, n)
}

func (p *planPoster) ClosingIssue(ctx context.Context, repo string, pull int) (int, error) {
	return p.gh.ClosingIssue(ctx, repo, pull)
}

func (p *planPoster) ToTestIssues(ctx context.Context, org string, number int) ([]projectIssue, error) {
	if p.boardErr != nil {
		return nil, p.boardErr
	}

	issues, err := p.gh.ToTestIssues(ctx, org, number)

	return slices.DeleteFunc(slices.Clone(issues), func(i projectIssue) bool {
		return slices.Contains(p.notToTest, i.Number)
	}), err
}

func (p *planPoster) OpenBackports(ctx context.Context, repo string, main int) ([]int, error) {
	if p.gh.lookupFails && slices.Contains(p.closed, 11) {
		p.gh.lookupFails = false
		return nil, errLookup
	}

	backports, err := p.gh.BackportIssues(ctx, repo, main)
	var open []int
	for _, b := range backports {
		if !slices.Contains(p.closed, b.Number) {
			open = append(open, b.Number)
		}
	}

	return open, err
}

// planParent is the main issue a plan gives backport #11, and whether it asks a person instead.
func planParent(t *testing.T, gh planGitHub) (plan *BumpPlan, parent int, manual bool) {
	t.Helper()
	cfg := &BumpConfig{PrefixBase: "fmor", Jobs: map[string]string{"rke2": "r"}}
	plan, err := PlanBumps(testContext(t), gh, cfg, "2026-11")
	if err != nil {
		t.Fatal(err)
	}

	for _, g := range plan.Groups {
		if slices.ContainsFunc(g.Backports, func(b *BumpIssue) bool { return b.Number == 11 }) {
			parent = g.Main.Number
		}
	}
	manual = slices.ContainsFunc(plan.Person, func(p BumpProblem) bool { return p.Number == 11 })

	return plan, parent, manual
}

// writePassedReport writes the report of plan with every check passed.
func writePassedReport(t *testing.T, plan *BumpPlan) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "report.md")
	if err := os.WriteFile(file, []byte(renderPassedReport(t, plan)), 0o600); err != nil {
		t.Fatal(err)
	}

	return file
}

func renderPassedReport(t *testing.T, plan *BumpPlan) string {
	t.Helper()
	validated := map[string]*BranchResult{}
	for _, target := range plan.Targets {
		r := &BranchResult{Target: target, Version: "rke2 version v1.37.2 (abcdef01)"}
		for _, c := range target.Checks {
			r.Results = append(r.Results, BumpResult{Cmd: c.Cmd, Expected: c.Expected, Output: []string{c.Expected}})
		}
		validated[target.Branch] = r
	}

	md, err := RenderBumpMD("rke2", "2026-11", plan.Groups, validated)
	if err != nil {
		t.Fatal(err)
	}

	return md
}

const leadsNowhere = "Backport of https://github.com/rancher/rke2/pull/50"

// freshPlanCase: backport #11 of #10, with the change made after the report was written.
type freshPlanCase struct {
	name, body    string
	offBoard      bool
	otherTitle    bool
	change        func(gh planGitHub)
	post, failing bool
}

func addMain90(gh planGitHub, title string) {
	gh.issues["rancher/31"] = append(gh.issues["rancher/31"], projectIssue{Repo: "rancher/rke2", Number: 90, Title: title})
}

var freshPlanCases = []freshPlanCase{
	{name: "unique title", body: leadsNowhere, post: true},
	{name: "unique link", body: leadsNowhere, offBoard: true, post: true},
	{name: "retry after closing the backport", body: leadsNowhere, offBoard: true, post: true, failing: true},
	{name: "reference removed", body: "Backport for #10", otherTitle: true, change: func(gh planGitHub) {
		gh.issues["rancher/31"][2].Body = ""
	}},
	{name: "reference leads nowhere", body: "Backport for #10", otherTitle: true, change: func(gh planGitHub) {
		gh.issues["rancher/31"][2].Body = leadsNowhere
	}},
	{name: "second title", body: leadsNowhere, change: func(gh planGitHub) {
		addMain90(gh, "Bump gateway-api to 1.7.0")
	}},
	{name: "second link", body: leadsNowhere, offBoard: true, change: func(gh planGitHub) {
		addMain90(gh, "Bump other chart")
		gh.backports[90] = gh.backports[10]
	}},
}

// boardFor is the plan fixture reduced to main #10, unrelated #30 and backport #11, on the board or off it.
func boardFor(tc freshPlanCase) planGitHub {
	src := planSource()
	board := src.issues["rancher/31"]
	bp := board[1]
	bp.Body = tc.body
	if tc.otherTitle || tc.offBoard {
		bp.Title = "[Release-1.37] Bump gateway components"
	}

	src.issues["rancher/31"] = []projectIssue{board[0], board[5]}
	src.backports = map[int][]projectIssue{}
	if tc.offBoard {
		src.backports[10] = []projectIssue{bp}
	} else {
		src.issues["rancher/31"] = append(src.issues["rancher/31"], bp)
	}

	return planGitHub{fakeBumpSource: src, lookupFails: tc.failing}
}

// Posting a saved report follows the rules of a fresh plan: a backport whose body leads nowhere needs
// a unique main issue by title on the board, or by GitHub's links off it.
func TestPostAgreesWithAFreshPlan(t *testing.T) {
	for _, tc := range freshPlanCases {
		t.Run(tc.name, func(t *testing.T) {
			gh := boardFor(tc)
			plan, parent, manual := planParent(t, gh)
			if parent != 10 || manual || len(plan.Targets) != 1 {
				t.Fatalf("first plan: #11 under #%d, manual %v, %d jobs", parent, manual, len(plan.Targets))
			}
			file := writePassedReport(t, plan)

			if tc.change != nil {
				tc.change(gh)
			}
			if _, now, manualNow := planParent(t, gh); (now == 10 && !manualNow) != tc.post {
				t.Fatalf("a fresh plan puts #11 under #%d (manual %v), the case expects post=%v", now, manualNow, tc.post)
			}

			poster := &planPoster{fakePoster: &fakePoster{}, gh: &gh}
			post := func() error {
				return postTestReport(testContext(t), poster, file, true, func(string, string, ...any) {})
			}
			err := post()
			if tc.failing {
				if !errors.Is(err, errLookup) || !slices.Equal(poster.closed, []int{11}) {
					t.Fatalf("first attempt: %v, closed %v", err, poster.closed)
				}
				err = post()
			}

			posted := len(poster.comments) == 2 && slices.Equal(poster.closed, []int{11, 10})
			untouched := len(poster.comments) == 0 && len(poster.closed) == 0
			if (tc.post && (err != nil || !posted)) || (!tc.post && (err == nil || !untouched)) {
				t.Fatalf("err %v, comments %q, closed %v", err, poster.comments, poster.closed)
			}
		})
	}
}

// The ledger binds a backport's steps to its main issue: a report moved to another main issue is
// checked again, and a backport reopened after its close keeps the main issue open.
func TestPostLedgerFollowsTheMainIssue(t *testing.T) {
	section := "<!-- bump-section rancher/rke2#10 backports=11 open= -->\nok\n" + sectionEnd + "\n"
	file := filepath.Join(t.TempDir(), "report.md")
	post := func(gh *fakePoster, report string) error {
		if err := os.WriteFile(file, []byte(report), 0o600); err != nil {
			t.Fatal(err)
		}

		return postTestReport(testContext(t), gh, file, true, func(string, string, ...any) {})
	}

	gh := &fakePoster{parent: 10, open: []int{12}}
	if err := post(gh, section); err != nil || !slices.Equal(gh.closed, []int{11}) {
		t.Fatalf("first post: %v, closed %v", err, gh.closed)
	}

	moved := strings.Replace(section, "#10 ", "#30 ", 1)
	if err := post(gh, moved); err == nil || len(gh.comments) != 2 || len(gh.closed) != 1 {
		t.Fatalf("report moved to #30: %v, comments %q, closed %v", err, gh.comments, gh.closed)
	}

	gh.open = []int{11}
	if err := post(gh, section); err != nil || slices.Contains(gh.closed, 10) {
		t.Fatalf("#11 reopened: %v, closed %v", err, gh.closed)
	}
}

// A backport added to To Test after the report, with only the title linking it, keeps the main open,
// also once the main issue left To Test.
func TestPostKeepsMainOpenForTitleBackport(t *testing.T) {
	for name, notToTest := range map[string][]int{"main in To Test": nil, "main moved": {10}} {
		gh := boardFor(freshPlanCase{body: "Backport for #10"})
		plan, _, _ := planParent(t, gh)
		file := writePassedReport(t, plan)

		main := gh.issues["rancher/31"][0]
		gh.issues["rancher/31"] = append(gh.issues["rancher/31"], projectIssue{
			Repo: main.Repo, Number: 12, Title: "[Release-1.36] " + main.Title, State: "OPEN",
		})
		poster := &planPoster{fakePoster: &fakePoster{}, gh: &gh, notToTest: notToTest}
		err := postTestReport(testContext(t), poster, file, true, func(string, string, ...any) {})
		if err != nil || !slices.Equal(poster.closed, []int{11}) {
			t.Errorf("%s: err %v, closed %v: #12 is open under #10", name, err, poster.closed)
		}
	}
}

// Closing reads the To Test board, so a board the token cannot read stops the post before any write;
// posting without closing does not need it.
func TestPostChecksBoardAccessFirst(t *testing.T) {
	errDenied := errors.New("project read denied")
	for _, closeIssues := range []bool{true, false} {
		gh := boardFor(freshPlanCase{body: "Backport for #10"})
		plan, _, _ := planParent(t, gh)
		file := writePassedReport(t, plan)

		poster := &planPoster{fakePoster: &fakePoster{}, gh: &gh, boardErr: errDenied}
		err := postTestReport(testContext(t), poster, file, closeIssues, func(string, string, ...any) {})
		if closeIssues && (!errors.Is(err, errDenied) || len(poster.comments)+len(poster.closed) != 0) {
			t.Errorf("closing: err %v, comments %q, closed %v", err, poster.comments, poster.closed)
		}
		if !closeIssues && (err != nil || len(poster.comments) != 2) {
			t.Errorf("posting only: err %v, comments %q", err, poster.comments)
		}
	}
}

// A backport this section closed skips the fallback only under the same main issue.
func TestPostLedgerFallbackFollowsTheMainIssue(t *testing.T) {
	gh := boardFor(freshPlanCase{body: leadsNowhere})
	plan, _, _ := planParent(t, gh)
	report := renderPassedReport(t, plan)
	file := filepath.Join(t.TempDir(), "report.md")
	poster := &planPoster{fakePoster: &fakePoster{}, gh: &gh}
	post := func(md string) error {
		if err := os.WriteFile(file, []byte(md), 0o600); err != nil {
			t.Fatal(err)
		}

		return postTestReport(testContext(t), poster, file, true, func(string, string, ...any) {})
	}
	if err := post(report); err != nil || !slices.Equal(poster.closed, []int{11, 10}) {
		t.Fatalf("first post: %v, closed %v", err, poster.closed)
	}

	moved := strings.Replace(report, "bump-section rancher/rke2#10 ", "bump-section rancher/rke2#30 ", 1)
	if err := post(moved); err == nil || len(poster.comments) != 2 || len(poster.closed) != 2 {
		t.Fatalf("report moved to #30: %v, comments %q, closed %v", err, poster.comments, poster.closed)
	}
}
