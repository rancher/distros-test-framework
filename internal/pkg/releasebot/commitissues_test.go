package releasebot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type fakeCommitSource struct {
	commits []compareCommit
	pulls   map[string]int
	links   map[int][]int
	titles  map[int]string
	issues  map[int]IssueState
	prs     map[int]bool
	files   map[int][]string
	open    []IssueState
}

func (*fakeCommitSource) LatestGA(context.Context, string, string) (version, note string, err error) {
	return "v1.37.2+k3s1", "", nil
}

func (f *fakeCommitSource) compareCommits(context.Context, string, string, string) ([]compareCommit, error) {
	return f.commits, nil
}

func (f *fakeCommitSource) mergedPull(_ context.Context, _, commit string) (int, error) {
	return f.pulls[commit], nil
}

func (f *fakeCommitSource) prLinks(_ context.Context, _ string, pr int) (title string, refs []int, err error) {
	return f.titles[pr], f.links[pr], nil
}

func (f *fakeCommitSource) item(_ context.Context, _ string, n int) (issue IssueState, pull, found bool, err error) {
	if f.prs[n] {
		return IssueState{}, true, true, nil
	}
	issue, found = f.issues[n]

	return issue, false, found, nil
}

func (f *fakeCommitSource) prFileNames(_ context.Context, _ string, pr int) (names []string, more bool, err error) {
	return f.files[pr], false, nil
}

func (f *fakeCommitSource) releaseCycle(context.Context, string, string) (string, []IssueState, error) {
	return "2026-11 Release Cycle", f.open, nil
}

func commit(sha, msg string) compareCommit {
	c := compareCommit{SHA: sha}
	c.Commit.Message = msg

	return c
}

// One entry per pull request; a bundle that links only PRs carries their issues, a PR with its own issue
// does not follow the PRs it mentions; CI-only and validated (closed or To Test/Done) changes have no gap.
func TestCommitReport(t *testing.T) {
	src := &fakeCommitSource{
		commits: []compareCommit{commit("aaaa", "backport"), commit("bbbb", "bundle"), commit("cccc", "e2e"),
			commit("dddd", "e2e again"), commit("eeee111122223333", "direct push\nbody"), commit("ffff", "bump"),
			commit("gggg", "closed off the board")},
		pulls: map[string]int{"aaaa": 101, "bbbb": 102, "cccc": 103, "dddd": 103, "ffff": 104, "gggg": 105},
		links: map[int][]int{101: {201, 999}, 102: {301, 302}, 301: {401}, 302: {402}, 999: {998}, 105: {501}},
		titles: map[int]string{
			101: "[Release-1.37] Fix", 102: "[release-1.37] Backports for 2026-11", 103: "CI", 104: "Bump",
		},
		issues: map[int]IssueState{
			201: {Number: 201, Status: "To Test"}, 401: {Number: 401, Closed: true, Status: "Done Issue"},
			402: {Number: 402, Status: "Working"}, 998: {Number: 998, Status: "Working"},
			501: {Number: 501, Closed: true, Status: "-"},
		},
		prs: map[int]bool{301: true, 302: true, 999: true},
		files: map[int][]string{
			101: {"pkg/x.go"}, 102: {"pkg/y.go"}, 103: {"tests/e2e/a.go", "docs/b.md"}, 104: {"scripts/version.sh"},
			105: {"pkg/z.go"},
		},
		open: []IssueState{{Number: 1, Status: "To Test"}, {Number: 2, Title: "Leak", Status: "Working"}},
	}

	r, err := commitReport(testContext(t), src, "k3s", "v1.37.3-rc1+k3s1")
	if err != nil {
		t.Fatal(err)
	}

	gaps := map[string][]string{}
	for _, c := range r.Changes {
		gaps[changeLink("k3s-io/k3s", c)] = c.Gaps()
	}
	want := map[string][]string{
		"[#101](https://github.com/k3s-io/k3s/pull/101)":                    nil,
		"[#102](https://github.com/k3s-io/k3s/pull/102)":                    {"#402 Working"},
		"[#103](https://github.com/k3s-io/k3s/pull/103)":                    nil,
		"[eeee11112222](https://github.com/k3s-io/k3s/commit/eeee11112222)": {"no pull request"},
		"[#104](https://github.com/k3s-io/k3s/pull/104)":                    {"no issue"},
		"[#105](https://github.com/k3s-io/k3s/pull/105)":                    nil,
	}
	if len(r.Changes) != 6 || !reflect.DeepEqual(gaps, want) {
		t.Fatalf("changes %d, gaps %v", len(r.Changes), gaps)
	}
	if got := CommitSummary(&r); !strings.Contains(got, "6 changes, 3 need attention, 2 validated, 1 CI/test only") ||
		!strings.Contains(got, "2026-11 Release Cycle: 1 open not in To Test") {
		t.Fatalf("summary %q", got)
	}

	md := RenderCommitReports([]CommitReport{r})
	if !strings.Contains(md, "[#402](https://github.com/k3s-io/k3s/issues/402) Working") ||
		!strings.Contains(md, "[#2](https://github.com/k3s-io/k3s/issues/2) Leak: Working") ||
		strings.Contains(md, "issues/1)") || strings.Contains(md, "998") {
		t.Fatalf("md:\n%s", md)
	}
}

// A body points at its own repository's issues and pulls only: URLs and #N, not other repos' references.
func TestBodyRefs(t *testing.T) {
	body := "Issue: https://github.com/k3s-io/k3s/issues/15010\nBackport: https://github.com/k3s-io/k3s/pull/15009\n" +
		"* #14904\nfixes (#12), see k3s-io/other#5 and https://github.com/other/repo/issues/7 and abc#8"

	if got := bodyRefs("k3s-io/k3s", body); !reflect.DeepEqual(got, []int{15010, 15009, 14904, 12}) {
		t.Fatalf("refs %v", got)
	}
}

// item tells an issue (with its board status) from a pull request; releaseCycle goes from the version's
// milestone due date to that month's release cycle and its open issues.
func TestCommitGitHubQueries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		board := `"projectItems": {"nodes": [{"fieldValueByName": null}, {"fieldValueByName": {"name": "To Test"}}]}`
		switch {
		case strings.Contains(req.Query, "issueOrPullRequest") && req.Variables["number"] == float64(7):
			_, _ = fmt.Fprint(w, `{"data": {"repository": {"issueOrPullRequest": {"__typename": "PullRequest"}}}}`)
		case strings.Contains(req.Query, "issueOrPullRequest"):
			_, _ = fmt.Fprintf(w, `{"data": {"repository": {"issueOrPullRequest": {"__typename": "Issue",
				"number": 9, "title": "Bug", "state": "OPEN", %s}}}}`, board)
		case req.Variables["q"] == "v1.37.3+k3s1":
			_, _ = fmt.Fprint(w, `{"data": {"repository": {"milestones": {"nodes": [
				{"title": "v1.37.3+k3s10", "dueOn": "2027-01-06T00:00:00Z"},
				{"title": "v1.37.3+k3s1", "dueOn": "2026-11-06T00:00:00Z"}]}}}}`)
		case req.Variables["q"] == "2026-11 Release Cycle":
			_, _ = fmt.Fprintf(w, `{"data": {"repository": {"milestones": {"nodes": [{"title": "2026-11 Release Cycle",
				"issues": {"nodes": [{"number": 9, "title": "Bug", "state": "OPEN", %s}]}}]}}}}`, board)
		default:
			t.Errorf("unexpected query %v", req.Variables)
		}
	}))
	defer srv.Close()
	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	ctx := testContext(t)

	if _, pull, found, err := gh.item(ctx, "k3s-io/k3s", 7); err != nil || !pull || !found {
		t.Fatalf("pull request: pull=%v found=%v err=%v", pull, found, err)
	}
	issue, pull, _, err := gh.item(ctx, "k3s-io/k3s", 9)
	if err != nil || pull || issue != (IssueState{Number: 9, Title: "Bug", Status: "To Test"}) {
		t.Fatalf("issue %+v pull=%v err=%v", issue, pull, err)
	}

	milestone, open, err := gh.releaseCycle(ctx, "k3s-io/k3s", "v1.37.3+k3s1")
	if err != nil || milestone != "2026-11 Release Cycle" || len(open) != 1 || open[0].Status != "To Test" {
		t.Fatalf("release cycle %q %+v %v", milestone, open, err)
	}
}
