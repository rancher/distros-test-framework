package releasebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const k3sRepo = "k3s-io/k3s"

type fakeCommitSource struct {
	gaFails map[string]bool
	commits []compareCommit
	pulls   map[string]int
	links   map[int][]issueRef
	titles  map[int]string
	issues  map[issueRef]IssueState
	prs     map[int]bool
	files   map[int][]string
	open    []IssueState
}

func (f *fakeCommitSource) LatestGA(_ context.Context, _, rc string) (version, note string, err error) {
	if f.gaFails[rc] {
		return "", "", errors.New("github is down")
	}

	return "v1.37.2+k3s1", "", nil
}

func (f *fakeCommitSource) compareCommits(context.Context, string, string, string) ([]compareCommit, error) {
	return f.commits, nil
}

func (f *fakeCommitSource) mergedPull(_ context.Context, _, commit string) (int, error) {
	return f.pulls[commit], nil
}

func (f *fakeCommitSource) prLinks(_ context.Context, _ string, pr int) (title string, refs []issueRef, err error) {
	return f.titles[pr], f.links[pr], nil
}

// item mirrors gitHub.item: an unknown number is an issue "not found".
func (f *fakeCommitSource) item(_ context.Context, ref issueRef) (issue IssueState, pull bool, err error) {
	if ref.Repo == k3sRepo && f.prs[ref.Number] {
		return IssueState{}, true, nil
	}
	if issue, found := f.issues[ref]; found {
		return issue, false, nil
	}

	return IssueState{Repo: ref.Repo, Number: ref.Number, Status: "not found", Missing: true}, false, nil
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

func local(n int) issueRef { return issueRef{Repo: k3sRepo, Number: n} }

func newCommitFixture() *fakeCommitSource {
	return &fakeCommitSource{
		commits: []compareCommit{
			commit("aaaa", "backport"), commit("bbbb", "bundle"), commit("cccc", "e2e"),
			commit("dddd", "e2e again"), commit("eeee111122223333", "direct push\nbody"), commit("ffff", "bump"),
			commit("gggg", "closed off the board"), commit("hhhh", "other repo"), commit("iiii", "typo"),
			commit("jjjj", "shared issue"), commit("kkkk", "typo in a bundle"), commit("llll", "e2e child"),
			commit("mmmm", "e2e child with an open issue"), commit("nnnn", "same PR twice"),
		},
		pulls: map[string]int{
			"aaaa": 101, "bbbb": 102, "cccc": 103, "dddd": 103, "ffff": 104, "gggg": 105,
			"hhhh": 106, "iiii": 107, "jjjj": 108, "kkkk": 109, "llll": 110, "mmmm": 111, "nnnn": 112,
		},
		links: map[int][]issueRef{
			101: {local(201), local(999)}, 102: {local(301), local(302), local(303)},
			301: {local(401)}, 302: {local(402)}, 999: {local(998)}, 105: {local(501)},
			106: {{Repo: "other/repo", Number: 42}}, 107: {local(77777)},
			108: {local(310), local(311)}, 310: {local(601)}, 311: {local(601)},
			109: {local(77777), local(312)}, 312: {local(602)}, 110: {local(313), local(314)}, 313: {local(603)},
			111: {local(315), local(316)}, 315: {local(604)}, 316: {local(402)}, 112: {local(317), local(317)},
		},
		titles: map[int]string{101: "[Release-1.37] Fix", 102: "[release-1.37] Backports for 2026-11", 103: "CI"},
		issues: map[issueRef]IssueState{
			local(201): {Number: 201, Status: "To Test"}, local(401): {Number: 401, Closed: true, Status: "Done Issue"},
			local(402): {Number: 402, Status: "Working"}, local(998): {Number: 998, Status: "Working"},
			local(501): {Number: 501, Closed: true, Status: "-"}, local(42): {Number: 42, Closed: true},
			{Repo: "other/repo", Number: 42}: {Repo: "other/repo", Number: 42, Status: "Working"},
			local(601):                       {Number: 601, Closed: true}, local(602): {Number: 602, Status: "Working"},
			local(603): {Number: 603, Closed: true, Status: "Done Issue"}, local(604): {Number: 604, Closed: true},
		},
		prs: map[int]bool{
			301: true, 302: true, 303: true, 999: true, 310: true, 311: true, 312: true, 313: true, 314: true,
			315: true, 316: true, 317: true,
		},
		files: map[int][]string{
			101: {"pkg/x.go"}, 102: {"pkg/y.go"}, 103: {"tests/e2e/a.go", "docs/b.md"},
			104: {"scripts/version.sh"}, 105: {"pkg/z.go"}, 106: {"pkg/w.go"}, 107: {"pkg/v.go"},
			108: {"pkg/u.go"}, 109: {"pkg/t.go"}, 110: {"pkg/s.go"}, 314: {"tests/e2e/x_test.go"},
			111: {"pkg/r.go"}, 112: {"pkg/q.go"}, 315: {"pkg/p.go"}, 316: {"tests/e2e/y_test.go"}, 317: {"pkg/o.go"},
		},
		open: []IssueState{{Number: 1, Status: "To Test"}, {Number: 2, Title: "Leak", Status: "Working"}},
	}
}

// One entry per PR; a bundle names its product PRs without an issue (a shared issue covers both, a typo
// hides none), a PR with its own issue follows no others, an issue keeps its repo, a wrong number is a gap.
func TestCommitReport(t *testing.T) {
	r, err := commitReport(testContext(t), newCommitFixture(), "k3s", "v1.37.3-rc1+k3s1")
	if err != nil {
		t.Fatal(err)
	}

	gaps := map[string][]string{}
	for _, c := range r.Changes {
		gaps[changeLink(k3sRepo, &c)] = c.Gaps()
	}
	want := map[string][]string{
		"[#101](https://github.com/k3s-io/k3s/pull/101)":                    nil,
		"[#102](https://github.com/k3s-io/k3s/pull/102)":                    {"#402 Working", "#303 has no issue"},
		"[#103](https://github.com/k3s-io/k3s/pull/103)":                    nil,
		"[eeee11112222](https://github.com/k3s-io/k3s/commit/eeee11112222)": {"no pull request"},
		"[#104](https://github.com/k3s-io/k3s/pull/104)":                    {"no issue"},
		"[#105](https://github.com/k3s-io/k3s/pull/105)":                    nil,
		"[#106](https://github.com/k3s-io/k3s/pull/106)":                    {"#42 Working"},
		"[#107](https://github.com/k3s-io/k3s/pull/107)":                    {"#77777 not found"},
		"[#108](https://github.com/k3s-io/k3s/pull/108)":                    nil,
		"[#109](https://github.com/k3s-io/k3s/pull/109)":                    {"#77777 not found", "#602 Working"},
		"[#110](https://github.com/k3s-io/k3s/pull/110)":                    nil,
		"[#111](https://github.com/k3s-io/k3s/pull/111)":                    nil,
		"[#112](https://github.com/k3s-io/k3s/pull/112)":                    {"#317 has no issue"},
	}
	if !reflect.DeepEqual(gaps, want) {
		t.Fatalf("gaps %v", gaps)
	}
	checkCommitSummary(t, &r)

	md := RenderCommitReports([]CommitReport{r})
	for _, want := range []string{
		"[#402](https://github.com/k3s-io/k3s/issues/402) Working",
		"[#303](https://github.com/k3s-io/k3s/pull/303) has no issue",
		"[other/repo#42](https://github.com/other/repo/issues/42) Working",
		"[#2](https://github.com/k3s-io/k3s/issues/2) Leak: Working",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("md lacks %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "issues/1)") || strings.Contains(md, "998") ||
		strings.Index(md, "**2026-11 Release Cycle") > strings.Index(md, "**Need an issue") {
		t.Fatalf("md:\n%s", md)
	}
}

// checkCommitSummary: the terminal shows the release cycle first, then each gap on a line of its own.
func checkCommitSummary(t *testing.T, r *CommitReport) {
	t.Helper()

	summary := CommitSummary(r)
	for _, want := range []string{
		"v1.37.3-rc1+k3s1 (since v1.37.2+k3s1)\n\n  2026-11 Release Cycle, open issues not in To Test: 1\n" +
			"    #2       Working    Leak\n\n" +
			"  13 changes: 7 need an issue in To Test or Done, 5 validated, 1 CI/test only\n",
		"    #102     [release-1.37] Backports for 2026-11\n" +
			gapIndent + "#402 Working\n" + gapIndent + "#303 has no issue\n",
		gapIndent + "other/repo#42 Working\n",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary lacks %q:\n%s", want, summary)
		}
	}
}

// One RC failing still reports the others, and the report names the failure.
func TestCheckCommitsKeepsGoing(t *testing.T) {
	src := newCommitFixture()
	src.gaFails = map[string]bool{"v1.36.7-rc1+k3s1": true}

	reports, err := checkCommits(testContext(t), src, Request{K3s: []string{"v1.36.7-rc1+k3s1", "v1.37.3-rc1+k3s1"}})
	if err == nil || len(reports) != 2 || reports[0].Err == "" || len(reports[1].Changes) != 13 {
		t.Fatalf("reports %d, err %v", len(reports), err)
	}
	if md := RenderCommitReports(reports); !strings.Contains(md, "## v1.36.7-rc1+k3s1\n\nThe check failed: github is down") {
		t.Fatalf("md:\n%s", md)
	}
}

// A body points at its own repository's issues and pulls only: URLs and #N, not other repos' references.
func TestBodyRefs(t *testing.T) {
	body := "Issue: https://github.com/k3s-io/k3s/issues/15010\nBackport: https://github.com/k3s-io/k3s/pull/15009\n" +
		"* #14904\nfixes (#12), see k3s-io/other#5 and https://github.com/other/repo/issues/7 and abc#8"

	if got := bodyRefs(k3sRepo, body); !reflect.DeepEqual(got, []int{15010, 15009, 14904, 12}) {
		t.Fatalf("refs %v", got)
	}
}

// fakeGraphQL answers the commit check's queries: board status from the QA board only, NOT_FOUND for a
// missing number, closing references with their repository, and a release cycle over two pages.
func fakeGraphQL(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		board := `"projectItems": {"nodes": [
			{"project": {"number": 2, "owner": {"login": "k3s-io"}}, "fieldValueByName": {"name": "Done"}},
			{"project": {"number": 6, "owner": {"login": "k3s-io"}}, "fieldValueByName": {"name": "Working"}}]}`
		n, q, after := req.Variables["number"], req.Variables["q"], req.Variables["after"]
		switch {
		case strings.Contains(req.Query, "issueOrPullRequest") && n == float64(7):
			_, _ = fmt.Fprint(w, `{"data": {"repository": {"issueOrPullRequest": {"__typename": "PullRequest"}}}}`)
		case strings.Contains(req.Query, "issueOrPullRequest") && req.Variables["owner"] == "other":
			_, _ = fmt.Fprint(w, `{"data": {"repository": {"issueOrPullRequest": {"__typename": "Issue", "number": 42,
				"title": "Elsewhere", "state": "OPEN", "projectItems": {"nodes": [
				{"project": {"number": 3, "owner": {"login": "other"}}, "fieldValueByName": {"name": "Done"}}]}}}}}`)
		case strings.Contains(req.Query, "issueOrPullRequest") && n == float64(404):
			_, _ = fmt.Fprint(w, `{"data": {"repository": {"issueOrPullRequest": null}}, "errors": [{"type": "NOT_FOUND",
				"message": "Could not resolve to an issue or pull request with the number of 404."}]}`)
		case strings.Contains(req.Query, "issueOrPullRequest"):
			_, _ = fmt.Fprintf(w, `{"data": {"repository": {"issueOrPullRequest": {"__typename": "Issue",
				"number": 9, "title": "Bug", "state": "OPEN", %s}}}}`, board)
		case strings.Contains(req.Query, "closingIssuesReferences"):
			_, _ = fmt.Fprint(w, `{"data": {"repository": {"pullRequest": {"title": "Fix",
				"body": "Issue: https://github.com/k3s-io/k3s/issues/15010", "closingIssuesReferences": {"nodes": [
				{"number": 42, "repository": {"nameWithOwner": "other/repo"}}]}}}}}`)
		case q == "v1.37.3+k3s1":
			_, _ = fmt.Fprint(w, `{"data": {"repository": {"milestones": {"nodes": [
				{"number": 1, "title": "v1.37.3+k3s10", "dueOn": "2027-01-06T00:00:00Z"},
				{"number": 2, "title": "v1.37.3+k3s1", "dueOn": "2026-11-06T00:00:00Z"}]}}}}`)
		case q == "2026-11 Release Cycle":
			_, _ = fmt.Fprint(w, `{"data": {"repository": {"milestones": {"nodes": [
				{"number": 411, "title": "2026-11 Release Cycle"}]}}}}`)
		case strings.Contains(req.Query, "milestone(number") && n == float64(411) && after == nil:
			_, _ = fmt.Fprintf(w, `{"data": {"repository": {"milestone": {"issues": {"pageInfo": {"hasNextPage": true,
				"endCursor": "c1"}, "nodes": [{"number": 9, "title": "Bug", %s}]}}}}}`, board)
		case strings.Contains(req.Query, "milestone(number") && after == "c1":
			_, _ = fmt.Fprint(w, `{"data": {"repository": {"milestone": {"issues": {"pageInfo": {"hasNextPage": false},
				"nodes": [{"number": 10, "title": "Late", "projectItems": {"nodes": []}}]}}}}}`)
		default:
			t.Errorf("unexpected query %v", req.Variables)
		}
	}))
}

func TestCommitGitHubQueries(t *testing.T) {
	srv := fakeGraphQL(t)
	defer srv.Close()
	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	ctx := testContext(t)

	if _, pull, err := gh.item(ctx, local(7)); err != nil || !pull {
		t.Fatalf("pull request: pull=%v err=%v", pull, err)
	}
	issue, pull, err := gh.item(ctx, local(9))
	if err != nil || pull || issue != (IssueState{Repo: k3sRepo, Number: 9, Title: "Bug", Status: "Working"}) {
		t.Fatalf("issue %+v pull=%v err=%v", issue, pull, err)
	}
	if other, _, err := gh.item(ctx, issueRef{Repo: "other/repo", Number: 42}); err != nil || other.Status != "-" ||
		other.Validated() {
		t.Fatalf("open issue on a board outside QA %+v err=%v", other, err)
	}
	if missing, _, err := gh.item(ctx, local(404)); err != nil || missing.Status != "not found" || !missing.Missing {
		t.Fatalf("missing number %+v err=%v", missing, err)
	}

	_, refs, err := gh.prLinks(ctx, k3sRepo, 5)
	if err != nil || !reflect.DeepEqual(refs, []issueRef{{Repo: "other/repo", Number: 42}, local(15010)}) {
		t.Fatalf("refs %v err=%v", refs, err)
	}

	milestone, open, err := gh.releaseCycle(ctx, k3sRepo, "v1.37.3+k3s1")
	want := []IssueState{
		{Repo: k3sRepo, Number: 9, Title: "Bug", Status: "Working"},
		{Repo: k3sRepo, Number: 10, Title: "Late", Status: "-"},
	}
	if err != nil || milestone != "2026-11 Release Cycle" || !reflect.DeepEqual(open, want) {
		t.Fatalf("release cycle %q %+v %v", milestone, open, err)
	}
}
