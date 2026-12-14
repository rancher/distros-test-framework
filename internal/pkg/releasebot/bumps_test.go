package releasebot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/resources"
)

// Patches as GitHub returns them for real bump PRs (rke2#11743, rke2#11926, k3s#14989).
const (
	gatewayAPIPatch = `@@ -68,7 +68,7 @@ charts:
   - version: 0.1.901
     filename: /charts/rke2-security-responder.yaml
     bootstrap: false
-  - version: 1.6.300
+  - version: 1.7.1
     filename: /charts/rke2-gateway-api-crd.yaml
     bootstrap: false
     package: rke2-gateway-api-crd`
	canalChartPatch = `@@ -1,6 +1,6 @@ charts:
-  - version: v3.32.2-build2026102200
+  - version: 3.33.101-build20261120
     filename: /charts/rke2-canal.yaml
     bootstrap: true`
	canalImagesPatch = `@@ -40,8 +40,9 @@ xargs -n1 -t docker image pull --quiet << EOF > build/images-canal.txt
-    ${REGISTRY}/rancher/hardened-calico:v3.32.2-build20261022
-    ${REGISTRY}/rancher/hardened-flannel:v0.28.10-build20261022
+    ${REGISTRY}/rancher/hardened-cni-plugins:v1.10.0-build20261110
+    ${REGISTRY}/rancher/hardened-calico:v3.33.1-build20261120
+    ${REGISTRY}/rancher/hardened-flannel:v0.28.11-build20261120`
	traefikManifestPatch = `@@ -7,7 +7,7 @@ metadata:
 spec:
-  chart: https://%{KUBERNETES_API}%/static/charts/traefik-crd-40.1.7+up40.1.0.tgz
+  chart: https://%{KUBERNETES_API}%/static/charts/traefik-crd-40.1.8+up40.1.0.tgz
 ---
-  chart: https://%{KUBERNETES_API}%/static/charts/traefik-40.1.7+up40.1.0.tgz
+  chart: https://%{KUBERNETES_API}%/static/charts/traefik-40.1.8+up40.1.0.tgz`
)

func TestBumpTitlesAndBranches(t *testing.T) {
	for title, branch := range map[string]string{
		"Bump gateway-api to 1.7.0":                                          "",
		"[Release-1.36] Bump gateway-api to 1.7.0":                           "release-1.36",
		"[Release 1.37] Update Canal with Flannel and Calico latest version": "release-1.37",
		"[Release-1.37] - Bump rke2-security-responder":                      "release-1.37",
		"Update Cilium chart to 1.20.501":                                    "",
	} {
		if !IsBumpTitle(title) || BranchOf(title) != branch {
			t.Fatalf("%q: bump %v, branch %q (want %q)", title, IsBumpTitle(title), BranchOf(title), branch)
		}
	}
	for _, title := range []string{"Validate SLES 16.1", "FIPS provider missing in NGINX Ingress Controller 1.25.1"} {
		if IsBumpTitle(title) {
			t.Fatalf("%q taken for a bump", title)
		}
	}

	for body, want := range map[string][2]int{
		"Backport: https://github.com/rancher/rke2/issues/11722":    {11722, 0},
		"Backport fix for Bump rke2-security-responder\n\n* #11757": {11757, 0},
		"Backport for #11882 ":                                 {11882, 0},
		"Backport: https://github.com/rancher/rke2/pull/11776": {0, 11776},
		"no reference here":                                    {0, 0},
	} {
		if issue, pull, err := parentOf("rancher/rke2", body); err != nil || issue != want[0] || pull != want[1] {
			t.Fatalf("ParentOf(%q) = %d, %d, want %v", body, issue, pull, want)
		}
	}
}

// Only version changes pass; an added image-only line (canal's cni-plugins) is a version change, a
// changed setting is not, also on an image's line.
func TestPureBump(t *testing.T) {
	for name, files := range map[string][]PRFile{
		"chart version": {{Name: "charts/chart_versions.yaml", Patch: gatewayAPIPatch}},
		"chart and images, one image added": {
			{Name: "charts/chart_versions.yaml", Patch: canalChartPatch},
			{Name: "scripts/build-images", Patch: canalImagesPatch},
		},
		"k3s manifest chart url": {{Name: "manifests/traefik.yaml", Patch: traefikManifestPatch}},
		"go.sum":                 {{Name: "go.sum", Patch: "-a v1 h1:x\n+a v2 h1:y\n+b v1 h1:z"}},
		// k3s#14993: a CI line fixed with the bump
		"CI file": {
			{
				Name:  ".github/workflows/integration.yaml",
				Patch: "-      run: go tool covdata\n+      run: sudo -E env go tool covdata",
			},
			{Name: "manifests/traefik.yaml", Patch: traefikManifestPatch},
		},
	} {
		if ok, why := PureBump(files); !ok {
			t.Fatalf("%s: not a pure bump: %s", name, why)
		}
		if _, unsupported := BumpChecks("k3s", files, nil); name == "CI file" && len(unsupported) != 0 {
			t.Fatalf("CI file: unsupported %v", unsupported)
		}
	}

	for name, patch := range map[string]string{
		"setting changed": "-  bootstrap: false\n+  bootstrap: true",
		"line added":      "+  newFlag: enabled",
		"line removed":    "-  oldFlag: enabled",
		"setting on an image's line": "-  - {image: rancher/hardened-calico:v3.32.2, privileged: false}\n" +
			"+  - {image: rancher/hardened-calico:v3.33.1, privileged: true}",
		"image key added": "+    image: rancher/hardened-calico:v3.33.1",
		"image removed":   "-    ${REGISTRY}/rancher/hardened-calico:v3.32.2 \\",
	} {
		if ok, _ := PureBump([]PRFile{{Name: "charts/chart_versions.yaml", Patch: patch}}); ok {
			t.Fatalf("%s: taken for a pure bump", name)
		}
	}
}

// The checks come from the PR: RKE2 chart files, the K3s server manifest and default node images; a
// file no rule covers is left to a person.
func TestBumpChecks(t *testing.T) {
	rke2Images := []string{"hardened-calico", "hardened-flannel"}

	gatewayAPI := []PRFile{{Name: "charts/chart_versions.yaml", Patch: gatewayAPIPatch}}
	checks, unsupported := BumpChecks("rke2", gatewayAPI, rke2Images)
	if len(unsupported) != 0 || len(checks) != 1 || checks[0].Expected != "rke2-gateway-api-crd-1.7.1.tgz" ||
		checks[0].Cmd != "sudo grep -h chart-url /var/lib/rancher/rke2/data/*/charts/rke2-gateway-api-crd.yaml" {
		t.Fatalf("gateway-api: %+v, unsupported %v", checks, unsupported)
	}

	checks, unsupported = BumpChecks("rke2", []PRFile{
		{Name: "charts/chart_versions.yaml", Patch: canalChartPatch},
		{Name: "scripts/build-images", Patch: canalImagesPatch},
	}, rke2Images)
	got := map[string]bool{}
	for _, c := range checks {
		got[c.Expected] = true

		// What the job runs: its JoinCommands must leave the grep pattern whole.
		runs := resources.JoinCommands(c.Cmd, " --kubeconfig=k")
		if strings.HasPrefix(c.Cmd, "kubectl") && (!strings.HasSuffix(runs, "$") || strings.Contains(runs, ",")) {
			t.Fatalf("the job runs %q", runs)
		}
	}
	if len(checks) != 4 || !got["rke2-canal-3.33.101-build20261120.tgz"] ||
		!got["rancher/hardened-calico:v3.33.1-build20261120"] || !got["rancher/hardened-flannel:v0.28.11-build20261120"] ||
		!got["v1.10.0-build20261110"] || len(unsupported) != 0 {
		t.Fatalf("canal (cni-plugins, no default image here, is read from the canal chart): %+v, unsupported %v",
			checks, unsupported)
	}

	// Calico is checked, Cilium is not: the issue cannot pass on Calico alone.
	_, unsupported = BumpChecks("rke2", []PRFile{{Name: "scripts/build-images", Patch: "" +
		"-    ${REGISTRY}/rancher/hardened-calico:v3.32.2\n+    ${REGISTRY}/rancher/hardened-calico:v3.33.1\n" +
		"-    ${REGISTRY}/rancher/mirrored-cilium-cilium:v1.18.1\n+    ${REGISTRY}/rancher/mirrored-cilium-cilium:v1.18.2"}},
		rke2Images)
	if len(unsupported) != 1 || !strings.HasPrefix(unsupported[0], "rancher/mirrored-cilium-cilium:v1.18.2") {
		t.Fatalf("calico and cilium: unsupported %v", unsupported)
	}

	checks, _ = BumpChecks("k3s", []PRFile{{Name: "manifests/traefik.yaml", Patch: traefikManifestPatch}}, nil)
	if len(checks) != 2 || checks[0].Expected != "traefik-crd-40.1.8+up40.1.0.tgz" ||
		checks[1].Cmd != "sudo grep -h static/charts/ /var/lib/rancher/k3s/server/manifests/traefik.yaml" {
		t.Fatalf("k3s traefik: %+v", checks)
	}

	_, unsupported = BumpChecks("rke2", []PRFile{{Name: "pkg/images/images.go", Patch: "-a v1\n+a v2"}}, rke2Images)
	if len(unsupported) != 1 || unsupported[0] != "pkg/images/images.go" {
		t.Fatalf("a file no rule covers: %v", unsupported)
	}
}

// One job per branch: every check in -cmd/-expectedValue, the install mode of an RC or a commit, an
// 8-character hostname prefix; a check the job cannot be given (a comma) is refused.
func TestBumpTargetJob(t *testing.T) {
	cfg := &BumpConfig{
		PrefixBase: "fmor",
		Jobs:       map[string]string{"rke2": "distros_qa/rke2-tests/rke2-version-bump_qainfra"},
	}
	target := &BumpTarget{Product: "rke2", Branch: "release-1.37", Version: "0123abcd", Commit: true, Checks: []BumpCheck{
		{What: "a", Cmd: "sudo grep -h chart-url /x/a.yaml", Expected: "a-1.tgz"},
		{What: "b", Cmd: "kubectl get node -o yaml : | grep rancher/b", Expected: "rancher/b:v2"},
	}}

	j, err := target.Job(cfg, "mower", "qa-infra-RC-1")
	if err != nil {
		t.Fatal(err)
	}
	want := `-tags=versionbump -cmd="sudo grep -h chart-url /x/a.yaml, kubectl get node -o yaml : | grep rancher/b" ` +
		`-expectedValue="a-1.tgz,rancher/b:v2" -destroy true`
	if j.Params["TEST_ARGS"] != want || j.Params["INSTALL_MODE"] != "INSTALL_RKE2_COMMIT" ||
		j.Params["HOSTNAME_PREFIX"] != "fmor137r" || j.Path != cfg.Jobs["rke2"] || j.Params["REPORT_TO_QASE"] != "" {
		t.Fatalf("job %+v", j)
	}

	target.Checks = append(target.Checks, BumpCheck{What: "c", Cmd: "echo a,b", Expected: "x"})
	if _, err = target.Job(cfg, "mower", "main"); err == nil || !strings.Contains(err.Error(), "comma") {
		t.Fatalf("a comma in a check: %v", err)
	}
}

// Backports go under the main issue their body points at; one whose main issue is not "To Test"
// still gets a group of its own.
func TestGroupBumps(t *testing.T) {
	issues := []*BumpIssue{
		{Repo: "rancher/rke2", Number: 1, Title: "Bump x"},
		{Repo: "rancher/rke2", Number: 2, Branch: "release-1.36", Parent: 1},
		{Repo: "rancher/rke2", Number: 3, Branch: "release-1.37", Parent: 1},
		{Repo: "rancher/rke2", Number: 5, Title: "[Release-1.35] Bump y", Branch: "release-1.35", Parent: 4},
	}

	issues = append(issues, &BumpIssue{
		Repo: "rancher/rke2", Number: 6, Title: "[Release-1.34] BUMP X", Branch: "release-1.34",
	})
	groups := GroupBumps(issues)
	if len(groups[0].Backports) != 3 {
		t.Fatalf("a backport naming nothing is grouped by title: %+v", groups[0].Backports)
	}
	groups[0].Backports = groups[0].Backports[:2]
	if len(groups) != 2 || groups[0].Main.Number != 1 || len(groups[0].Backports) != 2 ||
		groups[0].Backports[0].Branch != "release-1.37" || groups[1].Main.Number != 4 || groups[1].Main.Title != "Bump y" {
		t.Fatalf("groups %+v / %+v", groups[0], groups[1])
	}
}

// fakeBumpSource answers the planner from tables.
type fakeBumpSource struct {
	// "org/number"
	issues map[string][]projectIssue
	// by issue
	prs map[int][]BumpPR
	// by pull request
	files map[int][]PRFile
	tags  []string
	// "tag|commit"
	contains map[string]bool
	head     string
	// pulls are numbers that are pull requests; backports are by main issue, in any column
	pulls     map[int]bool
	backports map[int][]projectIssue
	// atRef is "ref|path" → content; later are a path's commits after the issue's, newest first
	atRef map[string]string
	later map[string][]fakeCommit
}

// fakeCommit is a commit's patch of one file and the pull request that merged it.
type fakeCommit struct{ by, patch string }

func (f *fakeBumpSource) FileAt(_ context.Context, _, path, ref string) (string, error) {
	return f.atRef[ref+"|"+path], nil
}

func (f *fakeBumpSource) BumpedBy(
	_ context.Context, _, _, path string, adds func(patch string) bool, _ []string,
) (string, error) {
	for _, c := range f.later[path] {
		if adds(c.patch) {
			return c.by, nil
		}
	}

	return "", nil
}

func (f *fakeBumpSource) BackportIssues(_ context.Context, _ string, issue int) ([]projectIssue, error) {
	return f.backports[issue], nil
}

// IssueRef finds the number among the boards' issues and backports; f.pulls are pull requests.
func (f *fakeBumpSource) IssueRef(_ context.Context, _ string, n int) (title, body string, pull bool, err error) {
	if f.pulls[n] {
		return "", "", true, nil
	}
	for _, issues := range f.issues {
		for _, i := range issues {
			if i.Number == n {
				return i.Title, i.Body, false, nil
			}
		}
	}
	for _, issues := range f.backports {
		for _, i := range issues {
			if i.Number == n {
				return i.Title, i.Body, false, nil
			}
		}
	}

	return "", "", false, nil
}

func (f *fakeBumpSource) ToTestIssues(_ context.Context, org string, number int) ([]projectIssue, error) {
	return f.issues[fmt.Sprintf("%s/%d", org, number)], nil
}

func (f *fakeBumpSource) MergedPRs(_ context.Context, _ string, number int) ([]BumpPR, error) {
	return f.prs[number], nil
}

func (*fakeBumpSource) ClosingIssue(_ context.Context, _ string, pull int) (int, error) {
	// the tests' main pull requests close the issue just before them
	return pull - 1, nil
}

func (f *fakeBumpSource) PRFiles(_ context.Context, _ string, number int) ([]PRFile, error) {
	return f.files[number], nil
}

func (f *fakeBumpSource) TagContains(_ context.Context, _, tag, commit string) (bool, error) {
	return f.contains[tag+"|"+commit], nil
}

func (f *fakeBumpSource) BranchHead(context.Context, string, string) (string, error) {
	return f.head, nil
}

func (f *fakeBumpSource) matchingTags(_ context.Context, _, prefix string) ([]string, error) {
	var out []string
	for _, t := range f.tags {
		if strings.HasPrefix(t, prefix) {
			out = append(out, t)
		}
	}

	return out, nil
}

// planSource is the RKE2 board TestPlanBumps plans.
func planSource() *fakeBumpSource {
	return &fakeBumpSource{
		issues: map[string][]projectIssue{"rancher/31": {
			{Repo: "rancher/rke2", Number: 10, Title: "Bump gateway-api to 1.7.0"},
			{Repo: "rancher/rke2", Number: 11, Title: "[Release 1.37] Bump gateway API to 1.7.0", Body: "Backport: #10"},
			{Repo: "rancher/rke2", Number: 12, Title: "[Release 1.36] Bump gateway API to 1.7.0", Body: ".../pull/11"},
			{Repo: "rancher/rke2", Number: 13, Title: "[Release 1.35] Bump gateway API to 1.7.0", Body: "Backport: #10"},
			{Repo: "rancher/rke2", Number: 20, Title: "Update CoreDNS chart to 1.50.801"},
			{Repo: "rancher/rke2", Number: 30, Title: "FIPS provider missing in NGINX"},

			// No main issue: the body names none and no To Test issue has the title.
			{Repo: "rancher/rke2", Number: 18, Title: "[Release 1.37] Bump gateway API CRDs"},

			// Cilium: the main issue is on the board, its backports in another column (Working).
			{Repo: "rancher/rke2", Number: 40, Title: "Update Cilium chart to 1.20.501"},

			// Two bumps of the same chart on release-1.34, to different versions.
			{Repo: "rancher/rke2", Number: 15, Title: "[Release 1.34] Bump gateway API to 1.7.0", Body: "Backport: #10"},
			{Repo: "rancher/rke2", Number: 17, Title: "Bump gateway API to 1.7.2"},
			{Repo: "rancher/rke2", Number: 16, Title: "[Release 1.34] Bump gateway API to 1.7.2", Body: "Backport: #17"},
		}},
		prs: map[int][]BumpPR{
			11: {{Number: 111, Base: "release-1.37", MergeCommit: "c137"}},
			12: {{Number: 112, Base: "release-1.36", MergeCommit: "c136"}},
			13: {{Number: 113, Base: "release-1.35", MergeCommit: "c135"}},
			15: {{Number: 115, Base: "release-1.34", MergeCommit: "c134a"}},
			16: {{Number: 116, Base: "release-1.34", MergeCommit: "c134b"}},
			18: {{Number: 118, Base: "release-1.37", MergeCommit: "c137b"}},
			41: {{Number: 141, Base: "release-1.35", MergeCommit: "c135c"}},
		},
		backports: map[int][]projectIssue{
			// on the board too
			10: {{Repo: "rancher/rke2", Number: 11, Title: "[Release 1.37] Bump gateway API to 1.7.0"}},
			40: {
				{
					Repo: "rancher/rke2", Number: 41, Title: "[Release-1.35] Update Cilium chart to 1.20.501",
					Body: "Backport #40",
				},
				// not merged
				{Repo: "rancher/rke2", Number: 42, Title: "[Release-1.36] Update Cilium chart to 1.20.501"},
			},
		},
		files: map[int][]PRFile{
			111: {{Name: "charts/chart_versions.yaml", Patch: gatewayAPIPatch}},
			112: {{Name: "charts/chart_versions.yaml", Patch: gatewayAPIPatch}},
			113: {{Name: "charts/chart_versions.yaml", Patch: "-  bootstrap: false\n+  bootstrap: true"}},
			115: {{Name: "charts/chart_versions.yaml", Patch: gatewayAPIPatch}},
			116: {{Name: "charts/chart_versions.yaml", Patch: strings.ReplaceAll(gatewayAPIPatch, "1.7.1", "1.7.2")}},
			118: {{Name: "charts/chart_versions.yaml", Patch: gatewayAPIPatch}},
			141: {{Name: "charts/chart_versions.yaml", Patch: "-  - version: 1.20.500\n+  - version: 1.20.501\n" +
				"     filename: /charts/rke2-cilium.yaml"}},
		},
		tags:     []string{"v1.37.2-rc1+rke2r1", "v1.37.2-rc2+rke2r1", "v1.36.6-rc2+rke2r1"},
		contains: map[string]bool{"v1.37.2-rc2+rke2r1|c137": true},
		head:     "deadbeef",
	}
}

// A plan validates clean backports, on the RC holding the merge or the branch head; every other issue
// is listed with its reason.
func TestPlanBumps(t *testing.T) {
	src := planSource()
	cfg := &BumpConfig{PrefixBase: "fmor", Jobs: map[string]string{"k3s": "k", "rke2": "r"}}

	plan, err := PlanBumps(testContext(t), src, cfg, "2026-11")
	if err != nil {
		t.Fatal(err)
	}

	if len(plan.Targets) != 3 {
		t.Fatalf("targets %+v", plan.Targets)
	}
	r135, r136, r137 := plan.Targets[0], plan.Targets[1], plan.Targets[2]
	if r135.Branch != "release-1.35" || len(r135.Checks) != 1 || r135.Checks[0].Issue != 41 ||
		r135.Checks[0].Expected != "rke2-cilium-1.20.501.tgz" {
		t.Fatalf("the off-board Cilium backport is validated: %+v", r135)
	}
	if r137.Branch != "release-1.37" || r137.Version != "v1.37.2-rc2+rke2r1" || r137.Commit || len(r137.Checks) != 1 ||
		r137.Checks[0].Issue != 11 {
		t.Fatalf("1.37 on its RC: %+v", r137)
	}
	if r136.Version != "deadbeef" || !r136.Commit {
		t.Fatalf("1.36 has no RC with the merge, so the branch head: %+v", r136)
	}

	reasons := map[int]string{}
	for _, p := range plan.Person {
		reasons[p.Number] = p.Reason
	}
	if !strings.Contains(reasons[13], "not only a version bump") ||
		!strings.Contains(reasons[20], "master is never validated") || !strings.Contains(reasons[18], "no main issue") ||
		!strings.Contains(reasons[15], "2 versions") || !strings.Contains(reasons[16], "2 versions") ||
		!strings.Contains(reasons[42], "no merged pull request into release-1.36") || reasons[40] != "" {
		t.Fatalf("person: %+v", plan.Person)
	}
	for _, g := range plan.Groups {
		if g.Main.Number == 0 {
			t.Fatalf("a group for issue #0: %+v", g.Backports)
		}
		if g.Main.Number == 40 && plan.backportStates(g) !=
			"#42 release-1.36 person (not in To Test), #41 release-1.35 validate (not in To Test)" {
			t.Fatalf("Cilium's backports: %s", plan.backportStates(g))
		}
	}
	if len(plan.NotBumps) != 1 || plan.NotBumps[0].Number != 30 {
		t.Fatalf("not bumps: %+v", plan.NotBumps)
	}

	// -bumps-product k3s: the RKE2 board is not read.
	cfg.Products = []string{"k3s"}
	if only, onlyErr := PlanBumps(testContext(t), src, cfg, "2026-11"); onlyErr != nil ||
		len(only.Targets)+len(only.Person)+len(only.NotBumps) != 0 {
		t.Fatalf("k3s only: %+v, %v", only, onlyErr)
	}
}

// metricsServerPatch is rke2#11847: the chart, its default image and addon-resizer, which the chart ships
// disabled.
const metricsServerPatch = `@@ -49,8 +49,8 @@ xargs -n1 -t $PULL_CMD_CORE << EOF >> $BUILD_DIR/images-core.txt
-    ${REGISTRY}/rancher/hardened-k8s-metrics-server:v0.9.0-build20261020
-    ${REGISTRY}/rancher/hardened-addon-resizer:1.8.24-build20261021
+    ${REGISTRY}/rancher/hardened-k8s-metrics-server:v0.9.1-build20261119
+    ${REGISTRY}/rancher/hardened-addon-resizer:1.8.24-build20261110`

// An image no default install runs is checked in the values of the chart its pull request bumps for it
// (the only one, or the one named after it: Traefik's two charts), in the chart file on the node; with
// no chart, two charts neither named after it, or on K3s, it is left to a person.
func TestBumpValuesChecks(t *testing.T) {
	chart := PRFile{
		Name:  "charts/chart_versions.yaml",
		Patch: "-  - version: 3.14.004\n+  - version: 3.14.7\n     filename: /charts/rke2-metrics-server.yaml",
	}
	images := PRFile{Name: "scripts/build-images", Patch: metricsServerPatch}

	checks, unsupported := BumpChecks("rke2", []PRFile{chart, images}, []string{"hardened-k8s-metrics-server"})
	want := "sudo grep -h chartContent /var/lib/rancher/rke2/data/*/charts/rke2-metrics-server.yaml" +
		" | sed s/.*chartContent.// | base64 -di | tar xzOf - rke2-metrics-server/values.yaml" +
		" | grep -v -E ^[[:space:]]*# | grep -A1 rancher/hardened-addon-resizer"
	if len(unsupported) != 0 || len(checks) != 3 || checks[2].Cmd != want || checks[2].Expected != "1.8.24-build20261110" ||
		checks[2].What != "hardened-addon-resizer image 1.8.24-build20261110 in rke2-metrics-server values" {
		t.Fatalf("metrics-server: %+v, unsupported %v", checks, unsupported)
	}
	if _, argsErr := (&BumpTarget{Checks: checks}).TestArgs(); argsErr != nil {
		t.Fatalf("the values check cannot be given to the job: %v", argsErr)
	}

	// The cilium chart names one operator image; its cloud variants are read from it.
	cilium := []PRFile{
		{Name: "charts/chart_versions.yaml", Patch: "-  - version: 1.20.500\n+  - version: 1.20.501\n" +
			"     filename: /charts/rke2-cilium.yaml"},
		{Name: "scripts/build-images", Patch: "+    ${REGISTRY}/rancher/mirrored-cilium-operator-aws:v1.20.5"},
	}
	if checks, _ = BumpChecks("rke2", cilium, nil); len(checks) != 2 ||
		!strings.HasSuffix(checks[1].Cmd, "| grep -A1 rancher/mirrored-cilium-operator") {
		t.Fatalf("cilium operator-aws: %+v", checks)
	}

	// rke2#12008: the traefik and traefik-crd charts and the image, read in rke2-traefik
	traefik := []PRFile{
		{Name: "charts/chart_versions.yaml", Patch: "-  - version: 42.4.201\n+  - version: 42.4.202\n" +
			"     filename: /charts/rke2-traefik.yaml\n     bootstrap: false\n-  - version: 42.4.201\n" +
			"+  - version: 42.4.202\n     filename: /charts/rke2-traefik-crd.yaml"},
		{Name: "scripts/build-images", Patch: "-    ${REGISTRY}/rancher/hardened-traefik:v3.7.19-build20261118\n" +
			"+    ${REGISTRY}/rancher/hardened-traefik:v3.7.20-build20261125"},
	}
	if checks, u := BumpChecks("rke2", traefik, nil); len(u) != 0 || len(checks) != 3 ||
		checks[2].What != "hardened-traefik image v3.7.20-build20261125 in rke2-traefik values" ||
		!strings.Contains(checks[2].Cmd, "tar xzOf - rke2-traefik/values.yaml") {
		t.Fatalf("traefik: %+v, unsupported %v", checks, u)
	}

	twoCharts := PRFile{Name: "charts/chart_versions.yaml", Patch: chart.Patch +
		"\n-  - version: 1.0.0\n+  - version: 1.0.1\n     filename: /charts/rke2-coredns.yaml"}
	for name, run := range map[string]func() []string{
		"no chart":   func() []string { _, u := BumpChecks("rke2", []PRFile{images}, nil); return u },
		"two charts": func() []string { _, u := BumpChecks("rke2", []PRFile{twoCharts, images}, nil); return u },
		"k3s":        func() []string { _, u := BumpChecks("k3s", []PRFile{images}, nil); return u },
	} {
		if u := run(); len(u) == 0 || !strings.Contains(u[0], "no single chart") {
			t.Fatalf("%s: unsupported %v", name, u)
		}
	}
}

// cniRoutingSource has a Canal backport, a generic one, and one whose checks need both CNI installs.
func cniRoutingSource() *fakeBumpSource {
	cniPatch := func(chart, version string) string {
		return "-  - version: 0.0.1\n+  - version: " + version + "\n     filename: /charts/" + chart + ".yaml"
	}
	return &fakeBumpSource{
		issues: map[string][]projectIssue{"rancher/31": {
			{Repo: "rancher/rke2", Number: 60, Title: "Update Canal"},
			{Repo: "rancher/rke2", Number: 61, Title: "[Release 1.37] Update Canal", Body: "#60"},
			{Repo: "rancher/rke2", Number: 62, Title: "Bump gateway API"},
			{Repo: "rancher/rke2", Number: 63, Title: "[Release 1.37] Bump gateway API", Body: "#62"},
			{Repo: "rancher/rke2", Number: 64, Title: "Update Canal and Cilium"},
			{Repo: "rancher/rke2", Number: 65, Title: "[Release 1.36] Update Canal and Cilium", Body: "#64"},
		}},
		prs: map[int][]BumpPR{
			61: {{Number: 161, Base: "release-1.37", MergeCommit: "c1"}},
			63: {{Number: 163, Base: "release-1.37", MergeCommit: "c2"}},
			65: {{Number: 165, Base: "release-1.36", MergeCommit: "c3"}},
		},
		files: map[int][]PRFile{
			161: {{Name: "charts/chart_versions.yaml", Patch: cniPatch("rke2-canal", "3.33.101")}},
			163: {{Name: "charts/chart_versions.yaml", Patch: gatewayAPIPatch}},
			165: {{
				Name:  "charts/chart_versions.yaml",
				Patch: cniPatch("rke2-canal", "3.33.101") + "\n" + cniPatch("rke2-cilium", "1.20.501"),
			}},
		},
		head: "deadbeef",
	}
}

// An issue runs on the job that installs the CNI its checks need (canal on the canal job), the others
// on the product's; one needing two CNIs goes to a person.
func TestBumpRoutesByCNI(t *testing.T) {
	src := cniRoutingSource()
	cfg := &BumpConfig{
		PrefixBase: "fmor", Jobs: map[string]string{"k3s": "k", "rke2": "r/generic"},
		CNIJobs: map[string][]CNIJob{"rke2": {
			{Name: "canal", Job: "r/canal", Components: []string{"rke2-canal", "hardened-calico"}},
			{Name: "cilium", Job: "r/generic", Components: []string{"rke2-cilium"}},
		}},
	}

	plan, err := PlanBumps(testContext(t), src, cfg, "2026-11")
	if err != nil {
		t.Fatal(err)
	}

	paths := map[string]string{}
	for _, tg := range plan.Targets {
		j, jobErr := tg.Job(cfg, "mower", "main")
		if jobErr != nil {
			t.Fatal(jobErr)
		}
		paths[j.Name] = fmt.Sprintf("%s %d %s", j.Path, tg.Checks[0].Issue, j.Params["HOSTNAME_PREFIX"])
	}
	if len(paths) != 2 || paths["rke2-bumps-137-canal"] != "r/canal 61 fmor137rc" ||
		paths["rke2-bumps-137"] != "r/generic 63 fmor137r" {
		t.Fatalf("jobs %v", paths)
	}
	if len(plan.Person) != 1 || plan.Person[0].Number != 65 ||
		plan.Person[0].Reason != "its checks need both the canal and the cilium install" {
		t.Fatalf("person %+v", plan.Person)
	}
}

// acceptedBumpsSource has two accepted backports (one an older Traefik a newer bump replaced) and two
// that stay with a person.
func acceptedBumpsSource() *fakeBumpSource {
	traefik := func(from, to string) string {
		return "-  - version: " + from + "\n+  - version: " + to + "\n     filename: /charts/rke2-traefik.yaml\n"
	}
	issue := func(n int, title string) []projectIssue {
		return []projectIssue{
			{Repo: "rancher/rke2", Number: n - 1, Title: title},
			{Repo: "rancher/rke2", Number: n, Title: "[Release 1.36] " + title, Body: fmt.Sprintf("#%d", n-1)},
		}
	}

	return &fakeBumpSource{
		issues: map[string][]projectIssue{"rancher/31": slices.Concat(issue(61, "Bump Traefik to v3.7.20"),
			issue(71, "Bump gateway-api to 1.7.0"), issue(81, "Bump Traefik to v3.7.19"), issue(91, "Bump x"))},
		prs: map[int][]BumpPR{
			61: {{Number: 161, Base: "release-1.36"}}, 71: {{Number: 171, Base: "release-1.36"}},
			81: {{Number: 171, Base: "release-1.36"}}, 91: {{Number: 191, Base: "release-1.36"}},
		},
		files: map[int][]PRFile{
			161: {{Name: "charts/chart_versions.yaml", Patch: traefik("40.1.27", "40.1.28")}},
			171: {{
				Name:  "charts/chart_versions.yaml",
				Patch: traefik("40.1.022", "40.1.27") + "     bootstrap: false\n-    package: rke2-traefik-1.34-1.36",
			}},
			191: {{Name: "charts/chart_versions.yaml", Patch: "-  bootstrap: false\n+  bootstrap: true"}},
		},
		head: "deadbeef",
		atRef: map[string]string{"deadbeef|charts/chart_versions.yaml": "charts:\n" + strings.ReplaceAll(
			strings.TrimPrefix(traefik("40.1.27", "40.1.28"), "-  - version: 40.1.27\n"), "+", "")},
		later: map[string][]fakeCommit{"charts/chart_versions.yaml": {{
			by:    "rancher/rke2#12010",
			patch: traefik("40.1.27", "40.1.28"),
		}}},
	}
}

// A backport the captain accepts is validated although its PR changes more than versions (a package
// line), and the older Traefik it set follows the branch's newer one instead of conflicting with the
// issue that bumped it; one not accepted, or with nothing to check, stays with a person.
func TestPlanBumpsAcceptsACaptainsIssue(t *testing.T) {
	src := acceptedBumpsSource()
	cfg := &BumpConfig{PrefixBase: "fmor", Jobs: map[string]string{"rke2": "r"}, Accepted: []int{71, 91}}

	plan, err := PlanBumps(testContext(t), src, cfg, "2026-11")
	if err != nil {
		t.Fatal(err)
	}

	if len(plan.Targets) != 1 || len(plan.Targets[0].Checks) != 2 {
		t.Fatalf("targets %+v, person %+v", plan.Targets, plan.Person)
	}
	if c := plan.Targets[0].Checks[1]; c.Issue != 71 || c.Expected != "rke2-traefik-40.1.28.tgz" ||
		c.Replaced != "40.1.27" || c.ReplacedBy != "rancher/rke2#12010" {
		t.Fatalf("accepted check %+v", c)
	}
	reasons := map[int]string{}
	for _, p := range plan.Person {
		reasons[p.Number] = p.Reason
	}
	if len(reasons) != 2 || !strings.Contains(reasons[81], "is not only a version bump") ||
		!strings.Contains(reasons[91], "no check yet for charts/chart_versions.yaml") {
		t.Fatalf("person %+v", plan.Person)
	}
	if got := plan.backportStates(plan.Groups[1]); got != "#71 release-1.36 validate (accepted)" {
		t.Fatalf("states %q", got)
	}
}

// A gateway-api bump ships inside a chart: its title asks for the CRDs' bundle version on the cluster,
// the version the title names; other titles get no such check, and a check without {{VERSION}} is refused.
func TestBumpTitleChecks(t *testing.T) {
	cfg, err := LoadBumpConfig("../../../config/releasebot/bumps.yaml")
	if err != nil {
		t.Fatal(err)
	}

	got := cfg.titleChecks(&BumpIssue{Number: 5, Title: "[Release-1.34] Bump gateway-api to 1.7.0"})
	if len(got) != 1 || got[0].What != "gateway-api bundle v1.7.0" || got[0].Expected != "v1.7.0" ||
		got[0].Cmd != "kubectl get crd gateways.gateway.networking.k8s.io -o yaml : | grep bundle-version" ||
		got[0].Issue != 5 {
		t.Fatalf("gateway-api checks %+v", got)
	}
	if _, argsErr := (&BumpTarget{Checks: got}).TestArgs(); argsErr != nil {
		t.Fatalf("the job cannot take the check: %v", argsErr)
	}
	// the job checks its TEST_ARGS split on spaces: "bundle-version: v1.7.0" cut its list short
	spaced := BumpCheck{What: "x bundle v1", Cmd: "c", Expected: "bundle-version: v1.7.0"}
	if _, argsErr := (&BumpTarget{Checks: []BumpCheck{spaced}}).TestArgs(); argsErr == nil {
		t.Fatal("a value with a space was passed to the job")
	}
	if other := cfg.titleChecks(&BumpIssue{Title: "Bump Traefik to v3.7.20"}); len(other) != 0 {
		t.Fatalf("traefik got %+v", other)
	}

	bad := filepath.Join(t.TempDir(), "bumps.yaml")
	raw := "jobs: {k3s: k, rke2: r}\ntitleChecks:\n  - {title: x, what: a b, cmd: c, expected: v1}\n"
	if writeErr := os.WriteFile(bad, []byte(raw), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	if _, loadErr := LoadBumpConfig(bad); loadErr == nil || !strings.Contains(loadErr.Error(), "{{VERSION}}") {
		t.Fatalf("a check without {{VERSION}} loaded: %v", loadErr)
	}
}

// rke2#11824: scripts/version.sh defaults become node-image checks for the variables with an image;
// klipper-lb has none (RKE2 runs it only with servicelb), so the issue goes to a person with the reason.
func TestVersionChecks(t *testing.T) {
	patch := "-KLIPPERHELM_VERSION=${KLIPPERHELM_VERSION:-v0.13.3-build20261021}\n" +
		"-KLIPPERLB_VERSION=${KLIPPERLB_VERSION:-v0.4.17}\n" +
		"+KLIPPERHELM_VERSION=${KLIPPERHELM_VERSION:-v0.14.0-build20261117}\n" +
		"+KLIPPERLB_VERSION=${KLIPPERLB_VERSION:-v0.4.18}\n" +
		"-ETCD_IMAGE_TAG=${ETCD_IMAGE_TAG:-v3.7.0-k3s1-build20261020}\n" +
		"+ETCD_IMAGE_TAG=${ETCD_IMAGE_TAG:-v3.7.1-k3s3-build20261119}"

	checks, unsupported := versionChecks(patch, map[string]string{"KLIPPERHELM_VERSION": "klipper-helm"})
	if len(checks) != 1 || checks[0].What != "klipper-helm image v0.14.0-build20261117" ||
		checks[0].Expected != "rancher/klipper-helm:v0.14.0-build20261117" ||
		!slices.Equal(unsupported, []string{"scripts/version.sh KLIPPERLB_VERSION", "scripts/version.sh ETCD_IMAGE_TAG"}) {
		t.Fatalf("checks %+v, unsupported %v", checks, unsupported)
	}
	if _, left := versionChecks("-x=1\n+x=2", nil); !slices.Equal(left, []string{"scripts/version.sh x=2"}) {
		t.Fatalf("a version.sh line that is no default: %v", left)
	}
	if _, left := versionChecks("-x=1", nil); !slices.Equal(left, []string{"scripts/version.sh"}) {
		t.Fatalf("a version.sh change that adds nothing: %v", left)
	}
}

// rke2#11835: the backports have no PR (the branches took CoreDNS in commits that name no issue), so
// their checks come from the main issue's master PR and follow the branch's newer chart; with no
// master PR either, a person takes it.
func TestPlanBumpsChecksABackportFromItsMainPR(t *testing.T) {
	src := &fakeBumpSource{
		issues: map[string][]projectIssue{"rancher/31": {
			{Repo: "rancher/rke2", Number: 50, Title: "Update CoreDNS chart to 1.50.801"},
			{Repo: "rancher/rke2", Number: 51, Title: "[Release-1.37] Update CoreDNS chart to 1.50.801", Body: "#50"},
			{Repo: "rancher/rke2", Number: 60, Title: "Bump x"},
			{Repo: "rancher/rke2", Number: 61, Title: "[Release-1.37] Bump x", Body: "#60"},
		}},
		prs: map[int][]BumpPR{50: {{Number: 150, Base: "master", MergeCommit: "m1"}}},
		files: map[int][]PRFile{150: {{
			Name:  "charts/chart_versions.yaml",
			Patch: "-  - version: 1.49.002\n+  - version: 1.50.801\n     filename: /charts/rke2-coredns.yaml",
		}}},
		head: "deadbeef",
		atRef: map[string]string{"deadbeef|charts/chart_versions.yaml": "charts:\n  - version: 1.50.802\n" +
			"    filename: /charts/rke2-coredns.yaml\n"},
	}
	cfg := &BumpConfig{PrefixBase: "fmor", Jobs: map[string]string{"rke2": "r"}}

	plan, err := PlanBumps(testContext(t), src, cfg, "2026-11")
	if err != nil {
		t.Fatal(err)
	}

	if len(plan.Targets) != 1 || len(plan.Targets[0].Checks) != 1 {
		t.Fatalf("targets %+v, person %+v", plan.Targets, plan.Person)
	}
	c := plan.Targets[0].Checks[0]
	if c.Issue != 51 || c.Expected != "rke2-coredns-1.50.802.tgz" || c.Replaced != "1.50.801" {
		t.Fatalf("check %+v", c)
	}
	if got := plan.backportStates(plan.Groups[0]); got != "#51 release-1.37 validate (checks from the main issue's PR)" {
		t.Fatalf("states %q", got)
	}
	if len(plan.Person) != 1 || plan.Person[0].Number != 61 || !strings.Contains(plan.Person[0].Reason, "nor into master") {
		t.Fatalf("person %+v", plan.Person)
	}
}

// A backport checked from its main issue's master PR does not move its branch's job off the RC: no RC
// holds a master merge commit.
func TestPlanBumpsFromMainKeepsTheRC(t *testing.T) {
	src := &fakeBumpSource{
		issues: map[string][]projectIssue{"rancher/31": {
			{Repo: "rancher/rke2", Number: 50, Title: "Update CoreDNS chart to 1.50.801"},
			{Repo: "rancher/rke2", Number: 51, Title: "[Release-1.37] Update CoreDNS chart to 1.50.801", Body: "#50"},
			{Repo: "rancher/rke2", Number: 70, Title: "Update metrics chart to 3.0.1"},
			{Repo: "rancher/rke2", Number: 71, Title: "[Release-1.37] Update metrics chart to 3.0.1", Body: "#70"},
		}},
		prs: map[int][]BumpPR{
			50: {{Number: 150, Base: "master", MergeCommit: "m1"}},
			71: {{Number: 171, Base: "release-1.37", MergeCommit: "b1"}},
		},
		files: map[int][]PRFile{
			150: {{
				Name:  "charts/chart_versions.yaml",
				Patch: "-  - version: 1.49.002\n+  - version: 1.50.801\n     filename: /charts/rke2-coredns.yaml",
			}},
			171: {{
				Name:  "charts/chart_versions.yaml",
				Patch: "-  - version: 3.0.0\n+  - version: 3.0.1\n     filename: /charts/rke2-metrics-server.yaml",
			}},
		},
		tags:     []string{"v1.37.3-rc1+rke2r1"},
		contains: map[string]bool{"v1.37.3-rc1+rke2r1|b1": true},
		head:     "deadbeef",
		atRef: map[string]string{"v1.37.3-rc1+rke2r1|charts/chart_versions.yaml": "charts:\n" +
			"  - version: 1.50.801\n    filename: /charts/rke2-coredns.yaml\n" +
			"  - version: 3.0.1\n    filename: /charts/rke2-metrics-server.yaml\n"},
	}
	cfg := &BumpConfig{PrefixBase: "fmor", Jobs: map[string]string{"rke2": "r"}}

	plan, err := PlanBumps(testContext(t), src, cfg, "2026-11")
	if err != nil {
		t.Fatal(err)
	}

	if len(plan.Targets) != 1 || len(plan.Targets[0].Checks) != 2 {
		t.Fatalf("targets %+v, person %+v", plan.Targets, plan.Person)
	}
	if got := plan.Targets[0]; got.Version != "v1.37.3-rc1+rke2r1" || got.Commit {
		t.Fatalf("installs %s (commit %v), want the RC", got.Version, got.Commit)
	}
}

// An RC that still sets the old chart lacks the FromMain backport's bump: the job installs the head,
// which has it.
func TestPlanBumpsFromMainUsesTheHeadOverAnOldRC(t *testing.T) {
	src := &fakeBumpSource{
		issues: map[string][]projectIssue{"rancher/31": {
			{Repo: "rancher/rke2", Number: 50, Title: "Update CoreDNS chart to 1.50.801"},
			{Repo: "rancher/rke2", Number: 51, Title: "[Release-1.37] Update CoreDNS chart to 1.50.801", Body: "#50"},
		}},
		prs: map[int][]BumpPR{50: {{Number: 150, Base: "master", MergeCommit: "m1"}}},
		files: map[int][]PRFile{150: {{
			Name:  "charts/chart_versions.yaml",
			Patch: "-  - version: 1.49.002\n+  - version: 1.50.801\n     filename: /charts/rke2-coredns.yaml",
		}}},
		tags: []string{"v1.37.3-rc1+rke2r1"},
		head: "deadbeef",
		atRef: map[string]string{
			"v1.37.3-rc1+rke2r1|charts/chart_versions.yaml": "charts:\n  - version: 1.49.002\n" +
				"    filename: /charts/rke2-coredns.yaml\n",
			"deadbeef|charts/chart_versions.yaml": "charts:\n  - version: 1.50.801\n" +
				"    filename: /charts/rke2-coredns.yaml\n",
		},
	}
	cfg := &BumpConfig{PrefixBase: "fmor", Jobs: map[string]string{"rke2": "r"}}

	plan, err := PlanBumps(testContext(t), src, cfg, "2026-11")
	if err != nil {
		t.Fatal(err)
	}

	if len(plan.Person) != 0 || len(plan.Targets) != 1 || len(plan.Targets[0].Checks) != 1 {
		t.Fatalf("targets %+v, person %+v", plan.Targets, plan.Person)
	}
	if got := plan.Targets[0]; got.Version != "deadbeef" || !got.Commit ||
		got.Checks[0].Expected != "rke2-coredns-1.50.801.tgz" {
		t.Fatalf("installs %s (commit %v), check %+v", got.Version, got.Commit, got.Checks[0])
	}
}

// The RC must show a FromMain backport's version: an older version.sh default, or a chart its file
// does not list, sends the job to the head.
func TestPlanBumpsFromMainUnconfirmedOnTheRCUsesTheHead(t *testing.T) {
	for name, pr := range map[string]PRFile{
		"older version.sh default": {
			Name: "scripts/version.sh",
			Patch: "-KLIPPERHELM_VERSION=${KLIPPERHELM_VERSION:-v0.13.3-build20261021}\n" +
				"+KLIPPERHELM_VERSION=${KLIPPERHELM_VERSION:-v0.14.0-build20261117}",
		},
		"chart not in the RC's file": {
			Name:  "charts/chart_versions.yaml",
			Patch: "-  - version: 1.49.002\n+  - version: 1.50.801\n     filename: /charts/rke2-coredns.yaml",
		},
	} {
		src := &fakeBumpSource{
			issues: map[string][]projectIssue{"rancher/31": {
				{Repo: "rancher/rke2", Number: 50, Title: "Bump x"},
				{Repo: "rancher/rke2", Number: 51, Title: "[Release-1.37] Bump x", Body: "#50"},
			}},
			prs:   map[int][]BumpPR{50: {{Number: 150, Base: "master", MergeCommit: "m1"}}},
			files: map[int][]PRFile{150: {pr}},
			tags:  []string{"v1.37.3-rc1+rke2r1"},
			head:  "deadbeef",
			atRef: map[string]string{
				"v1.37.3-rc1+rke2r1|scripts/version.sh": "KLIPPERHELM_VERSION=" +
					"${KLIPPERHELM_VERSION:-v0.13.3-build20261021}\n",
				"deadbeef|scripts/version.sh": "KLIPPERHELM_VERSION=${KLIPPERHELM_VERSION:-v0.14.0-build20261117}\n",
				"v1.37.3-rc1+rke2r1|charts/chart_versions.yaml": "charts:\n  - version: 3.0.1\n" +
					"    filename: /charts/rke2-metrics-server.yaml\n",
			},
		}
		cfg := &BumpConfig{
			PrefixBase: "fmor", Jobs: map[string]string{"rke2": "r"},
			VersionImages: map[string]map[string]string{"rke2": {"KLIPPERHELM_VERSION": "klipper-helm"}},
		}

		plan, err := PlanBumps(testContext(t), src, cfg, "2026-11")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if len(plan.Person) != 0 || len(plan.Targets) != 1 {
			t.Fatalf("%s: targets %+v, person %+v", name, plan.Targets, plan.Person)
		}
		if got := plan.Targets[0]; got.Version != "deadbeef" || !got.Commit {
			t.Fatalf("%s: installs %s (commit %v), want the head", name, got.Version, got.Commit)
		}
	}
}

// An RC whose version.sh sets the FromMain backport's default keeps the job on the RC.
func TestPlanBumpsFromMainVersionDefaultOnTheRC(t *testing.T) {
	src := &fakeBumpSource{
		issues: map[string][]projectIssue{"rancher/31": {
			{Repo: "rancher/rke2", Number: 50, Title: "Bump klipper-helm"},
			{Repo: "rancher/rke2", Number: 51, Title: "[Release-1.37] Bump klipper-helm", Body: "#50"},
		}},
		prs: map[int][]BumpPR{50: {{Number: 150, Base: "master", MergeCommit: "m1"}}},
		files: map[int][]PRFile{150: {{
			Name: "scripts/version.sh",
			Patch: "-KLIPPERHELM_VERSION=${KLIPPERHELM_VERSION:-v0.13.3-build20261021}\n" +
				"+KLIPPERHELM_VERSION=${KLIPPERHELM_VERSION:-v0.14.0-build20261117}",
		}}},
		tags: []string{"v1.37.3-rc1+rke2r1"},
		head: "deadbeef",
		atRef: map[string]string{"v1.37.3-rc1+rke2r1|scripts/version.sh": "" +
			"KLIPPERLB_VERSION=${KLIPPERLB_VERSION:-v0.4.18}\n" +
			"KLIPPERHELM_VERSION=${KLIPPERHELM_VERSION:-v0.14.0-build20261117}\n"},
	}
	cfg := &BumpConfig{
		PrefixBase: "fmor", Jobs: map[string]string{"rke2": "r"},
		VersionImages: map[string]map[string]string{"rke2": {"KLIPPERHELM_VERSION": "klipper-helm"}},
	}

	plan, err := PlanBumps(testContext(t), src, cfg, "2026-11")
	if err != nil {
		t.Fatal(err)
	}

	if len(plan.Person) != 0 || len(plan.Targets) != 1 {
		t.Fatalf("targets %+v, person %+v", plan.Targets, plan.Person)
	}
	if got := plan.Targets[0]; got.Version != "v1.37.3-rc1+rke2r1" || got.Commit ||
		got.Checks[0].Expected != "rancher/klipper-helm:v0.14.0-build20261117" {
		t.Fatalf("installs %s (commit %v), check %+v", got.Version, got.Commit, got.Checks[0])
	}
}

// version.sh defaults are read and matched like charts and image lists, so a later bump is followed.
func TestVersionDefaultsAreFollowed(t *testing.T) {
	versions := versionsIn("rke2", versionScript, "KLIPPERHELM_VERSION=${KLIPPERHELM_VERSION:-v0.14.1}\n")
	if !slices.Equal(versions["KLIPPERHELM_VERSION default"], []string{"v0.14.1"}) {
		t.Fatalf("versions %v", versions)
	}

	later := "-KLIPPERHELM_VERSION=${KLIPPERHELM_VERSION:-v0.14.0}\n+KLIPPERHELM_VERSION=${KLIPPERHELM_VERSION:-v0.14.1}"
	keys := []string{"KLIPPERHELM_VERSION default"}
	if !setsVersion("rke2", versionScript, later, keys, "v0.14.1") ||
		setsVersion("rke2", versionScript, later, keys, "v0.14.0") {
		t.Fatal("setsVersion does not match the default the patch adds")
	}
}

func TestNewerVersion(t *testing.T) {
	for _, tc := range []struct {
		a, b  string
		newer bool
	}{
		{"3.33.101-build20261120", "3.33.103-build20261120", true},
		{"v1.10.0-build20261110", "v1.10.0-build20261120", true},
		{"v0.28.1005", "0.28.1101", true},
		{"1.9.0", "1.10.0", true},
		{"40.1.8+up40.1.0", "40.1.9+up40.1.0", true},
		{"1.20.502", "1.20.501", false},
		{"1.20.501", "1.20.501", false},
		{"v1.2.3", "v1.2.3-build20261120", false},
	} {
		if got := newerVersion(tc.a, tc.b); got != tc.newer {
			t.Errorf("newerVersion(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}

// A later bump in the version installed (rke2#11949 after the Canal backport), where the issue's PR set
// it (cilium's cni-plugins aside), is what the job checks; two tags there (also over the two sections
// one PR set) or an older one go to a person.
func TestPlanBumpsFollowsANewerBump(t *testing.T) {
	cfg := &BumpConfig{PrefixBase: "fmor", Jobs: map[string]string{"rke2": "r"}, DefaultImages: map[string][]string{
		"rke2": {"hardened-cni-plugins", "hardened-calico", "hardened-flannel", "hardened-multus-cni"},
	}}

	plan, err := PlanBumps(testContext(t), newerBumpSource(), cfg, "2026-11")
	if err != nil {
		t.Fatal(err)
	}

	if len(plan.Targets) != 1 || len(plan.Targets[0].Checks) != 3 {
		t.Fatalf("targets %+v, person %+v", plan.Targets, plan.Person)
	}
	got := map[string]string{}
	for _, c := range plan.Targets[0].Checks {
		got[c.What] = c.Expected + " | " + c.Replaced + " | " + c.ReplacedBy
		if strings.HasPrefix(c.Expected, "rancher/") && c.Replaced != "" && !strings.HasSuffix(c.Cmd, "build20261120$") {
			t.Fatalf("grep still targets the previous tag: %s", c.Cmd)
		}
	}
	want := map[string]string{
		"rke2-canal chart 3.33.103-build20261120": "rke2-canal-3.33.103-build20261120.tgz | 3.33.101-build20261120 | " +
			"rancher/rke2#11949",
		"hardened-cni-plugins image v1.10.0-build20261120": "rancher/hardened-cni-plugins:v1.10.0-build20261120 | " +
			"v1.10.0-build20261110 | ",
		"hardened-flannel image v0.28.11-build20261120": "rancher/hardened-flannel:v0.28.11-build20261120 |  | ",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("checks %v", got)
	}

	reasons := map[int]string{}
	for _, p := range plan.Person {
		reasons[p.Number] = p.Reason
	}
	if len(reasons) != 3 || !strings.Contains(reasons[71], `"v3.33.2-build20261125, v3.33.3-build20261125"`) ||
		!strings.Contains(reasons[81], `"v4.0.0-build20261022" in scripts/build-images, where its PR set v4.1.0`) ||
		!strings.Contains(reasons[91], `"v1.10.0-build20261120, v1.10.0-build20261130"`) {
		t.Fatalf("person %+v", plan.Person)
	}
}

// newerBumpSource: release-1.34 backports of Canal (its head bumped the chart and cni-plugins again),
// Calico (two tags at the head), Multus (older at the head) and cni-plugins for two CNIs.
func newerBumpSource() *fakeBumpSource {
	canal := "@@ -16,3 +16,3 @@ xargs -n1 -t $PULL_CMD_CORE << EOF > $BUILD_DIR/images-canal.txt\n"
	bump := func(image, from, to string) string {
		return canal + "-    ${REGISTRY}/rancher/" + image + ":" + from + "\n+    ${REGISTRY}/rancher/" + image + ":" + to
	}
	issue := func(n int, title string) []projectIssue {
		return []projectIssue{
			{Repo: "rancher/rke2", Number: n - 1, Title: title},
			{Repo: "rancher/rke2", Number: n, Title: "[Release 1.34] " + title, Body: fmt.Sprintf("#%d", n-1)},
		}
	}

	return &fakeBumpSource{
		issues: map[string][]projectIssue{"rancher/31": slices.Concat(
			issue(61, "Update Canal"), issue(71, "Bump Calico"), issue(81, "Bump Multus"), issue(91, "Bump CNI plugins"))},
		prs: map[int][]BumpPR{
			61: {{Number: 161, Base: "release-1.34", MergeCommit: "c1"}},
			71: {{Number: 171, Base: "release-1.34"}}, 81: {{Number: 181, Base: "release-1.34"}},
			91: {{Number: 191, Base: "release-1.34"}},
		},
		files: map[int][]PRFile{
			161: {
				{Name: "charts/chart_versions.yaml", Patch: "-  - version: 3.33.100-build20261022\n" +
					"+  - version: 3.33.101-build20261120\n     filename: /charts/rke2-canal.yaml"},
				{Name: "scripts/build-images", Patch: bump("hardened-cni-plugins", "v1.9.1", "v1.10.0-build20261110") +
					"\n-    ${REGISTRY}/rancher/hardened-flannel:v0.28.10\n" +
					"+    ${REGISTRY}/rancher/hardened-flannel:v0.28.11-build20261120"},
			},
			171: {{Name: "scripts/build-images", Patch: bump("hardened-calico", "v3.32.0", "v3.33.1-build20261120")}},
			181: {{Name: "scripts/build-images", Patch: bump("hardened-multus-cni", "v4.0.0", "v4.1.0")}},
			// canal's and cilium's cni-plugins, at two tags at the head
			191: {{Name: "scripts/build-images", Patch: bump("hardened-cni-plugins", "v1.9.1", "v1.10.0-build20261110") +
				"\n" + strings.ReplaceAll(bump("hardened-cni-plugins", "v1.9.1", "v1.10.0-build20261110"),
				"$PULL_CMD_CORE << EOF > $BUILD_DIR/images-canal.txt", "$PULL_CMD << EOF > $BUILD_DIR/images-cilium.txt")}},
		},
		head: "deadbeef",
		atRef: map[string]string{
			"deadbeef|charts/chart_versions.yaml": "charts:\n  - version: 3.33.103-build20261120\n" +
				"    filename: /charts/rke2-canal.yaml\n    bootstrap: true\n",
			// each CNI lists cni-plugins at its own tag
			"deadbeef|scripts/build-images": "xargs -n1 -t $PULL_CMD_CORE << EOF > $BUILD_DIR/images-canal.txt\n" +
				"    ${REGISTRY}/rancher/hardened-cni-plugins:v1.10.0-build20261120\n" +
				"    ${REGISTRY}/rancher/hardened-flannel:v0.28.11-build20261120\n" +
				"    ${REGISTRY}/rancher/hardened-calico:v3.33.2-build20261125\n" +
				"    ${REGISTRY}/rancher/hardened-calico:v3.33.3-build20261125\n" +
				"    ${REGISTRY}/rancher/hardened-multus-cni:v4.0.0-build20261022\nEOF\n\n" +
				"xargs -n1 -t $PULL_CMD << EOF > $BUILD_DIR/images-cilium.txt\n" +
				"    ${REGISTRY}/rancher/hardened-cni-plugins:v1.10.0-build20261130\nEOF\n",
		},
		// newest first: a newer bump of another chart to the same version string did not replace canal's
		later: map[string][]fakeCommit{"charts/chart_versions.yaml": {
			{by: "rancher/rke2#11111", patch: "-  - version: 1.0.0\n+  - version: 3.33.103-build20261120\n" +
				"     filename: /charts/rke2-other.yaml"},
			{by: "rancher/rke2#11949", patch: "-  - version: 3.33.101-build20261120\n" +
				"+  - version: 3.33.103-build20261120\n     filename: /charts/rke2-canal.yaml"},
		}},
	}
}

// A backport's body may name another backport (k3s#14753 names #14749) or a pull request: the main
// issue is the one they lead to, however long the chain; two backports naming each other lead nowhere.
func TestResolveParent(t *testing.T) {
	src := &fakeBumpSource{
		issues: map[string][]projectIssue{"k3s-io/6": {
			{Repo: "k3s-io/k3s", Number: 14747, Title: "Bump x"},
			{Repo: "k3s-io/k3s", Number: 14749, Title: "[Release-1.36] Bump x", Body: "Backport of #14747"},
			{Repo: "k3s-io/k3s", Number: 14770, Title: "Deep"},
			{Repo: "k3s-io/k3s", Number: 14771, Title: "[Release-1.37] Deep", Body: "* #14770"},
			{Repo: "k3s-io/k3s", Number: 14772, Title: "[Release-1.36] Deep", Body: "* #14771"},
			{Repo: "k3s-io/k3s", Number: 14773, Title: "[Release-1.35] Deep", Body: "* #14772"},
			{Repo: "k3s-io/k3s", Number: 14774, Title: "[Release-1.34] Deep", Body: "* #14773"},
			{Repo: "k3s-io/k3s", Number: 14780, Title: "[Release-1.37] Loop", Body: "* #14781"},
			{Repo: "k3s-io/k3s", Number: 14781, Title: "[Release-1.36] Loop", Body: "* #14780"},
		}},
		pulls: map[int]bool{14761: true},
	}
	for body, want := range map[string]int{
		"Backport of #14749": 14747, "Backport of #14747": 14747, "Fixed by #14761": 14760, "nothing": 0,
		"https://github.com/rancher/rke2/issues/14747 K3S-IO/K3S#14770": 14770,
		"* #14774": 14770, "* #14780": 0,
	} {
		if got, err := resolveParent(testContext(t), src, "k3s-io/k3s", body); err != nil || got != want {
			t.Fatalf("resolveParent(%q) = %d, %v; want %d", body, got, err, want)
		}
	}
}

// FileAt asks for the ref as given (an RC's "+" escaped), decodes GitHub's wrapped base64, takes a
// missing file as empty and refuses a file GitHub sends no content for (over 1 MB).
func TestFileAt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != "v1.37.2-rc1+rke2r1" {
			t.Errorf("ref %q", r.URL.Query().Get("ref"))
		}
		switch r.URL.Path {
		case "/repos/rancher/rke2/contents/scripts/build-images":
			encoded := base64.StdEncoding.EncodeToString([]byte("line one\nline two\n"))
			_, _ = fmt.Fprintf(w, `{"content": %q, "encoding": "base64"}`, encoded[:8]+"\n"+encoded[8:])
		case "/repos/rancher/rke2/contents/big":
			_, _ = fmt.Fprint(w, `{"content": "", "encoding": "none"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	ref := "v1.37.2-rc1+rke2r1"

	got, err := gh.FileAt(testContext(t), "rancher/rke2", "scripts/build-images", ref)
	if err != nil || got != "line one\nline two\n" {
		t.Fatalf("FileAt = %q, %v", got, err)
	}
	if got, err := gh.FileAt(testContext(t), "rancher/rke2", "gone", ref); err != nil || got != "" {
		t.Fatalf("missing file = %q, %v", got, err)
	}
	if _, err := gh.FileAt(testContext(t), "rancher/rke2", "big", ref); err == nil ||
		!strings.Contains(err.Error(), "content not returned") {
		t.Fatalf("big file: %v", err)
	}
}

// BumpedBy names the merged pull request of the newest commit of the path, after the issue's merge,
// that sets the version where the check reads it: not another chart at the same version, not another
// CNI's section of the image list (also when one commit sets both), not an older commit.
func TestBumpedBy(t *testing.T) {
	canalList := "xargs -n1 -t $PULL_CMD_CORE << EOF > $BUILD_DIR/images-canal.txt"
	canal := "@@ -16,3 +16,3 @@ " + canalList + "\n"
	cilium := "@@ -33,3 +33,3 @@ xargs -n1 -t $PULL_CMD << EOF > $BUILD_DIR/images-cilium.txt\n"
	plugins := "+    ${REGISTRY}/rancher/hardened-cni-plugins:v1.10.0-build20261120"
	calico := "+    ${REGISTRY}/rancher/hardened-calico:v3.33.2-build20261125"
	chart := func(name string) string {
		return "-  - version: 1.0.0\n+  - version: 3.33.103-build20261120\n     filename: /charts/" + name + ".yaml"
	}
	// each path's commits newest first, down to the issue's merge (c1, i1), and their patches
	commits := map[string]string{
		"charts/chart_versions.yaml": `[{"sha":"c3"}, {"sha":"c2"}, {"sha":"c1"}, {"sha":"c0"}]`,
		"scripts/build-images":       `[{"sha":"i5"}, {"sha":"i4"}, {"sha":"i3"}, {"sha":"i2"}, {"sha":"i1"}, {"sha":"i0"}]`,
	}
	files := map[byte]string{'c': "charts/chart_versions.yaml", 'i': "scripts/build-images"}
	patches := map[string]string{
		"c3": chart("rke2-other"), "c2": chart("rke2-canal"),
		"i4": cilium + plugins, "i3": canal + plugins, "i2": canal + plugins,
		// one tag for both CNIs in one commit: canal's section is not lost to cilium's
		"i5": canal + calico + "\n" + cilium + calico,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sha, pulls := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/repos/rancher/rke2/commits/"), "/pulls")
		switch {
		case r.URL.Path == "/repos/rancher/rke2/commits":
			_, _ = fmt.Fprint(w, commits[r.URL.Query().Get("path")])
		case pulls:
			// an open pull request, then the merged one: #1190<the commit's digit>
			_, _ = fmt.Fprintf(w, `[{"number": 1, "merged_at": null}, {"number": 1190%c, "merged_at": "2026-11-24"}]`,
				sha[1])
		case patches[sha] != "":
			_, _ = fmt.Fprintf(w, `{"files": [{"filename": %q, "patch": %q}]}`, files[sha[0]], patches[sha])
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}

	for _, tc := range []struct{ path, key, version, want string }{
		{files['c'], "rke2-canal chart", "3.33.103-build20261120", "rancher/rke2#11902"},
		{files['i'], "hardened-cni-plugins image|" + sectionOf(canalList), "v1.10.0-build20261120", "rancher/rke2#11903"},
		{files['i'], "hardened-calico image|" + sectionOf(canalList), "v3.33.2-build20261125", "rancher/rke2#11905"},
	} {
		adds := func(patch string) bool { return setsVersion("rke2", tc.path, patch, []string{tc.key}, tc.version) }
		got, err := gh.BumpedBy(testContext(t), "rancher/rke2", "deadbeef", tc.path, adds, []string{"c1", "i1"})
		if err != nil || got != tc.want {
			t.Errorf("BumpedBy %s = %q, %v; want %s", tc.path, got, err, tc.want)
		}
	}
}

func TestParentRepository(t *testing.T) {
	const repo = "k3s-io/k3s"
	src := &fakeBumpSource{}
	for _, ref := range []string{
		"https://github.com/rancher/rke2/issues/14747", "rancher/rke2#14747", "https://github.com/other/repo/pull/14761",
		"[#14747](https://github.com/rancher/rke2/issues/14747)", "`other/repo#14747`",
	} {
		pi := &projectIssue{Repo: repo, Number: 9, Title: "[Release-1.36] Bump x", Body: "Backport of " + ref}
		plan := &BumpPlan{}
		issue, err := plan.classify(testContext(t), src, &BumpConfig{}, "k3s", pi)
		if err != nil || issue != nil || len(plan.Person) != 1 {
			t.Errorf("%s: issue %+v, manual %+v, err %v", ref, issue, plan.Person, err)
		}
	}
}

func TestClosingIssueRepository(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[
		{"number":11,"repository":{"nameWithOwner":"other/repo"}},
		{"number":22,"repository":{"nameWithOwner":"Rancher/RKE2"}}]}}}}}`)
	}))
	defer srv.Close()

	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	n, err := gh.ClosingIssue(testContext(t), "rancher/rke2", 10)
	if err != nil || n != 22 {
		t.Fatalf("closing issue = %d, %v", n, err)
	}
}

func TestOpenBackportsThroughClosedIssue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string
			Variables struct{ Number int }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		nodes := ""
		if strings.Contains(req.Query, "CONNECTED_EVENT") {
			if req.Variables.Number == 2 {
				nodes = `{"source":{"number":4,"state":"MERGED","repository":{"nameWithOwner":"rancher/rke2"}}}`
			}
		} else {
			// 1 <- closed 2 <- open 3, and 2's merged PR 4 <- open 5. Both paths loop back to 2.
			n, state := 2, "CLOSED"
			switch req.Variables.Number {
			case 2:
				n, state = 3, "OPEN"
			case 4:
				n, state = 5, "OPEN"
			}

			nodes = fmt.Sprintf(`{"source":{"number":%d,"title":"[Release-1.36] Bump x","state":%q,
			"repository":{"nameWithOwner":"rancher/rke2"}}}`, n, state)
		}
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"issueOrPullRequest":{"timelineItems":{"nodes":[%s]}}}}}`, nodes)
	}))
	defer srv.Close()

	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	ns, err := gh.OpenBackports(testContext(t), "rancher/rke2", 1)
	if err != nil || !slices.Equal(ns, []int{3, 5}) {
		t.Fatalf("open backports = %v, %v", ns, err)
	}
}

func TestNodeImageFilter(t *testing.T) {
	checks, _ := imageChecks("+docker.io/rancher/foo:v1.2.3", []string{"foo"})
	if len(checks) != 1 {
		t.Fatal(checks)
	}
	cmd := resources.JoinCommands(checks[0].Cmd, " --kubeconfig=k")
	_, filter, ok := strings.Cut(cmd, "| ")
	if !ok {
		t.Fatal(cmd)
	}
	grep := exec.Command("sh", "-c", filter)
	grep.Stdin = strings.NewReader("- docker.io/rancher/foo:v1.2.3-rc1\n- docker.io/rancher/foo:v1.2.30\n" +
		"- docker.io/rancher/foo:v1x2x3\n- docker.io/rancher/foo:v1.2.3\n")
	out, err := grep.CombinedOutput()
	if err != nil || string(out) != "- docker.io/rancher/foo:v1.2.3\n" {
		t.Fatalf("%s: %q, %v", filter, out, err)
	}
}

// parentSelectionCases are bodies of backport #11 and the main issue a plan gives it (0: a person).
var parentSelectionCases = []struct {
	body string
	want int
}{
	{"Related #30. Backport for #10", 10},
	{"Related #30. Backport of https://github.com/rancher/rke2/pull/21", 20},
	{"[Backport #30](https://github.com/other/project/issues/30)", 0},
	{"[Backport #30](https://github.com/rancher/rke2/issues/10)", 10},
	{"Related #30. Backport for [the fix](https://github.com/rancher/rke2/issues/10)", 10},
	{"Related #30. Backport of other/repo#10", 0},
	{"Related #30. Backport of [#10](https://example.invalid/issues/10)", 0},
	{"[Backport #30](https://github.com/rancher/rke2/issues/10#issuecomment-123)", 10},
	{"Backport for #10, #30", 0},
	{"Backport for #10 / #30", 0},
	{"Backport for #10/#30", 0},
	{"Backport of #10. Backport of #30", 0},
	{"Backport for #10 and #30", 0},
	{"#30 or #10", 0},
	{"Backport: #10. Backport of rancher/rke2#10", 10},
	{"Related #30. Backport of issue #10", 10},
	{"Backport of issue #10 and issue #30", 0},
	{"Backport of issue #10 and PR #30", 0},
	{"[Backport #30][fix]\n\n[fix]: https://github.com/rancher/rke2/issues/10", 0},
	{"[Backport #30]\n\n[backport #30]: https://github.com/rancher/rke2/issues/10", 0},
	{"[Backport\n#30][fix]\n\n[fix]: https://github.com/rancher/rke2/issues/10", 0},
	{"[Backport\n#30](https://github.com/other/project/issues/10)", 0},
	{"[Backport\n#30](https://github.com/rancher/rke2/issues/10)", 10},
	{"Backport of **#10** and **#30**", 0},
	{"Backport of `#10` and `#30`", 0},
	{"Related #30. Backport for _#10_", 10},
	{"Related #30. Backport for __rancher/rke2#10__", 10},
	{"[Backport #30\n](https://github.com/rancher/rke2/issues/10)", 10},
	{"[Backport #30\r\n](https://github.com/rancher/rke2/issues/10)", 10},
	{"[Backport\r\n#30](https://github.com/other/project/issues/10)", 0},
	{"[Draft\n\nBackport for #10\n\n[Related](https://github.com/rancher/rke2/issues/30)", 10},
	{"[Draft\r\n\r\nBackport for #10\r\n\r\n[Related](https://github.com/rancher/rke2/issues/30)", 10},
	{"[Backport #30 [Release-1.37]](https://github.com/rancher/rke2/issues/10)", 10},
	{"[Backport #30 [Release-1.37]](https://github.com/other/project/issues/10)", 0},
	{"<a href=\"https://github.com/rancher/rke2/issues/10\">Backport #30</a>", 0},
	{"Backport for #10, see [the notes][1].\n\n[1]: https://example.invalid/notes", 0},
	{"Related #30. Backport for [the fix](/rancher/rke2/issues/10)", 10},
	{"Backport for [the fix](/rancher/rke2/issues/30)", 30},
	{"Related #30. Backport for [the fix](https://example.invalid/issues/10)", 0},
	{"Related #30. See [the notes](https://example.invalid/notes)", 30},
	{"[Backport #30]\n\n> [Backport #30]: https://github.com/rancher/rke2/issues/10", 0},
	{"Related #10. Old example: `[Backport](https://github.com/rancher/rke2/issues/30)`", 10},
	{"Backport for #10\n\n```\nBackport for #30\n```", 10},
	{"Backport fix for Bump `traefik` to v3\n\n* #10", 10},
	{"Backport for #10 <!-- Backport for #30 -->", 10},
	{"\\[Backport #30\\](https://github.com/rancher/rke2/issues/10)", 0},
	{"Related #30. Backport for https://github.com/rancher/rke2/issues/10", 10},
	{"Related #30. Backport for <https://github.com/rancher/rke2/issues/10>", 10},
	{"Related #30. Backport for https://example.invalid/issues/10", 0},
	{"Related #30. Backport for <https://example.invalid/issues/10>", 0},
	{"Related #10.\n\nOld example:\n\n    Backport for #30", 10},
	{"Related #10.\n\nOld example:\n\n    [Backport](https://github.com/rancher/rke2/issues/30)", 10},
	{"Related #30.\n\nBackport fix for Bump `traefik` to v3\n\n* #10", 0},
	{"Related #30.\n\nBackport fix for Bump `traefik` to v3\n\n* `#10`", 0},
	{"Related #30. Backport for `#10`", 0},
	{"Related #30. Backport for <b>#10</b>", 10},
	{"<p>Backport for #10</p>", 0},
	{"[Backport #30 [Release-1.37]](/rancher/rke2/issues/10)", 10},
	{"Related #30. Backport for `issue #10`", 0},
	{"Related #30. Backport for `#10 and #20`", 0},
	{"Backport for:\n\n1. #10", 10},
	{"Backport for:\n\n1. #10\n2. #30", 0},
	{"Backport for:\n\n1. #10 (chart)\n2. #30 (images)", 0},
	{"Backport for:\n\n* #10\n* #30", 0},
	{"Backport for:\n\n- [First](/rancher/rke2/issues/10)\n- [Second](/rancher/rke2/issues/30)", 0},
	{"Backport for #10.\n\nOther checks:\n\n* verify version\n* read #30", 10},
	{"Backport for ~~#30~~ #10", 0},
	{"Backport for ~~[old](/rancher/rke2/issues/30)~~ [current](/rancher/rke2/issues/10)", 0},
	{"Backport for #30.\n\nCorrection: use `#10` instead.", 0},
	{"Bundle also includes `#10`.\n\nBackport for #30.", 0},
	{"Backport for #30.\n\n<p>Correction: use #10 instead.</p>", 0},
	{"Backport for &#35;10", 10},
	{"Backport for &#x23;10", 10},
	{"Related #30.\n\nBackport fix for Bump traefik to v3\n\n* ~~#10~~", 0},
	{"Related #30.\n\nBackport fix for Bump traefik to v3\n\n* ~~[source](/rancher/rke2/issues/10)~~", 0},
	{"~~Backport for #10~~\n\nRelated #30.", 0},
	{"~~Backport for #10~~", 0},
	{"~~[Backport](/rancher/rke2/issues/10)~~\n\nRelated #30.", 0},
	{"~~Backport for #30~~\n\nBackport for #10", 10},
	{"Backport for ~~#30~~\n\nBackport for #10", 0},
	{"~~Pending~~\n\nBackport for #10.", 10},
	{"~~Pending~~\n\n#10", 10},
	{"Bump the chart version.", 10},
}

func TestBumpParentSelection(t *testing.T) {
	for _, tc := range parentSelectionCases {
		t.Run(tc.body, func(t *testing.T) {
			src := planSource()
			src.issues["rancher/31"][1].Body = tc.body
			cfg := &BumpConfig{PrefixBase: "fmor", Jobs: map[string]string{"rke2": "r"}}
			plan, err := PlanBumps(testContext(t), src, cfg, "2026-11")
			if err != nil {
				t.Fatal(err)
			}

			parent := 0
			for _, group := range plan.Groups {
				for _, bp := range group.Backports {
					if bp.Number == 11 {
						parent = group.Main.Number
					}
				}
			}
			manual := slices.ContainsFunc(plan.Person, func(p BumpProblem) bool { return p.Number == 11 })
			if parent != tc.want || manual != (tc.want == 0) {
				t.Fatalf("parent #%d, manual %v, want #%d (0 means manual)", parent, manual, tc.want)
			}
		})
	}
}

func TestOpenBackportsSharedPR(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = fmt.Fprint(w, `{"title":"Bump x"}`)
			return
		}
		var req struct {
			Query     string
			Variables struct{ Number int }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}

		n := req.Variables.Number
		nodes := ""
		switch {
		case strings.Contains(req.Query, "CONNECTED_EVENT") && (n == 10 || n == 20):
			nodes = `{"source":{"number":50,"state":"MERGED","merged":true,"mergeCommit":{"oid":"sha"},
				"repository":{"nameWithOwner":"rancher/rke2"}}}`
		case !strings.Contains(req.Query, "CONNECTED_EVENT") && n == 50:
			nodes = `{"source":{"number":21,"title":"[Release-1.36] Bump x","state":"OPEN",
				"body":"Related #10. Backport for #20","repository":{"nameWithOwner":"rancher/rke2"}}}`
		}
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"issueOrPullRequest":{"timelineItems":{"nodes":[%s]}}}}}`, nodes)
	}))
	defer srv.Close()

	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	for main, want := range map[int][]int{10: nil, 20: {21}} {
		got, err := gh.OpenBackports(testContext(t), "rancher/rke2", main)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("open backports of #%d = %v, %v, want %v", main, got, err, want)
		}
	}
}

func TestAmbiguousBumpParents(t *testing.T) {
	src := planSource()
	board := src.issues["rancher/31"]
	board[1].Body = ""
	src.issues["rancher/31"] = append(board, projectIssue{Repo: "rancher/rke2", Number: 90, Title: board[0].Title})
	src.backports[40][0].Body = ""
	src.backports[20] = []projectIssue{src.backports[40][0]}

	cfg := &BumpConfig{PrefixBase: "fmor", Jobs: map[string]string{"rke2": "r"}}
	plan, err := PlanBumps(testContext(t), src, cfg, "2026-11")
	if err != nil {
		t.Fatal(err)
	}

	// #11 has two matching main titles, so neither main issue may close while it is open.
	for _, g := range plan.Groups {
		if (g.Main.Number == 10 || g.Main.Number == 90) && !slices.Contains(g.Unresolved, 11) {
			t.Errorf("#%d can close while #11 may be its backport", g.Main.Number)
		}
	}

	// #11 has two matching main titles. Off-board #41 was discovered through two different mains.
	for _, n := range []int{11, 41} {
		if !slices.ContainsFunc(plan.Person, func(p BumpProblem) bool { return p.Number == n }) {
			t.Errorf("#%d should need a person", n)
		}
		for _, g := range plan.Groups {
			if slices.ContainsFunc(g.Backports, func(b *BumpIssue) bool { return b.Number == n }) {
				t.Errorf("ambiguous #%d attached to #%d", n, g.Main.Number)
			}
		}
	}
}

func TestClosingIssueAmbiguous(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[
		{"number":10,"repository":{"nameWithOwner":"rancher/rke2"}},
		{"number":20,"repository":{"nameWithOwner":"rancher/rke2"}}]}}}}}`)
	}))
	defer srv.Close()

	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	n, err := gh.ClosingIssue(testContext(t), "rancher/rke2", 50)
	if n != 0 || !errors.Is(err, errAmbiguousParent) {
		t.Fatalf("closing issue = %d, %v", n, err)
	}
}
