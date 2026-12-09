package releasebot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeCycleSource struct {
	listed    []IssueState
	others    map[int]IssueState
	bodies    map[int]string
	pulls     map[int][]PullState
	backports map[int][]int
}

func (*fakeCycleSource) ClosingIssue(context.Context, string, int) (int, error) { return 0, nil }

// IssueRef: #99999 is not on GitHub, and reading #88888 fails.
func (f *fakeCycleSource) IssueRef(_ context.Context, repo string, n int) (title, body string, pull bool, err error) {
	switch n {
	case 99999:
		return "", "", false, fmt.Errorf("github /repos/%s/issues/%d: %w: {}", repo, n, errGitHubNotFound)
	case 88888:
		return "", "", false, errors.New("github /repos/k3s-io/k3s/issues/88888: 403 Forbidden: rate limit exceeded")
	}

	return f.state(n).Title, f.bodies[n], false, nil
}

func (*fakeCycleSource) milestone(_ context.Context, repo, title string) (*milestoneNode, error) {
	if repo != k3sRepo {
		return nil, nil
	}

	return &milestoneNode{Number: 416, Title: title}, nil
}

func (f *fakeCycleSource) milestoneIssues(_ context.Context, _ string, _ int, openOnly bool) ([]IssueState, error) {
	var issues []IssueState
	for _, i := range f.listed {
		if !openOnly || !i.Closed {
			issues = append(issues, i)
		}
	}

	return issues, nil
}

func (f *fakeCycleSource) state(n int) IssueState {
	for _, i := range f.listed {
		if i.Number == n {
			return i
		}
	}

	return f.others[n]
}

func (f *fakeCycleSource) item(_ context.Context, ref issueRef) (issue IssueState, pull bool, err error) {
	return f.others[ref.Number], false, nil
}

func (f *fakeCycleSource) timelinePulls(_ context.Context, _ string, n int) ([]PullState, error) {
	return f.pulls[n], nil
}

func (f *fakeCycleSource) backportsReferencing(_ context.Context, _ string, refs []int, open bool) ([]projectIssue, error) {
	var found []projectIssue
	for _, ref := range refs {
		for _, n := range f.backports[ref] {
			state := "OPEN"
			if f.state(n).Closed {
				state = "CLOSED"
			}
			if !open || state == "OPEN" {
				found = append(found, projectIssue{Number: n, Body: f.bodies[n], State: state})
			}
		}
	}

	return found, nil
}

func newCycleFixture() *fakeCycleSource {
	return &fakeCycleSource{
		listed: []IssueState{
			{Number: 14900, Title: "Load balancer", Status: "Working"},
			{Number: 15110, Title: "[Release-1.37] Load balancer", Status: "To Test"},
			{Number: 15111, Title: "[Release-1.36] Load balancer", Status: "Working"},
			{Number: 15113, Title: "[Release-1.33] Load balancer", Closed: true, Status: "Done Issue"},
			{Number: 50, Title: "Done already", Closed: true, Status: "Done Issue"},
			{Number: 51, Title: "[Release-1.37] Done already", Closed: true, Status: "Done Issue"},
			{Number: 70, Title: "Shared fix A", Status: "To Test"},
			{Number: 71, Title: "Shared fix B", Status: "To Test"},
			{Number: 73, Title: "[Release-1.37] Shared fix B", Status: "Working"},
			{Number: 74, Title: "[Release-1.36] Shared fix", Status: "Working"},
			{Number: 15071, Title: "DirectRouting", Status: "To Test"},
			{Number: 20, Title: "Scale down", Status: "Working"},
			{Number: 23, Title: "[Release-1.37] Scale down", Status: "To Test"},
			{Number: 30, Title: "[Release-1.36] Old fix", Status: "Working"},
			{Number: 40, Title: "[Release-1.37] Stray", Status: "Working"},
			{Number: 60, Title: "[Release-1.34] Load balancer", Status: "Working"},
			{Number: 63, Title: "[Release-1.31] Load balancer", Closed: true, Status: "Done Issue"},
			{Number: 76, Title: "[Release-1.36] Scale down", Status: "Working"},
			{Number: 84, Title: "[Release-1.33] Deep fix", Status: "Working"},
		},
		others: cycleOthers(),
		bodies: map[int]string{
			30: "Backport fix for Old fix\n\n* #31", 51: "* #50", 60: "* #61", 61: "* #14900", 73: "* #71",
			15110: "* #14900", 62: "* #15110", 63: "* #62", 76: "* #99999",
			81: "* #80", 82: "* #81", 83: "* #82", 84: "* #83", 87: "* #82",
		},
		pulls: map[int][]PullState{
			14900: {{Number: 14999, State: "MERGED", Base: "main"}},
			14999: {
				{Number: 15065, State: "MERGED", Base: "release-1.37"},
				{Number: 15066, State: "MERGED", Base: "release-1.34"},
			},
			15111: {{Number: 15200, State: "OPEN", Base: "release-1.36"}},
			20:    {{Number: 21, State: "MERGED", Base: "master"}, {Number: 22, State: "MERGED", Base: "release-1.37"}},
			31:    {{Number: 32, State: "MERGED", Base: "main"}, {Number: 33, State: "CLOSED", Base: "release-1.36"}},
			70:    {{Number: 72, State: "MERGED", Base: "main"}},
			71:    {{Number: 72, State: "MERGED", Base: "main"}},
			80:    {{Number: 85, State: "MERGED", Base: "main"}},
			85:    {{Number: 86, State: "MERGED", Base: "release-1.33"}},
		},
		backports: map[int][]int{
			14900: {15110, 15112, 15113}, 14999: {15111}, 20: {23, 76}, 32: {30, 34}, 50: {51}, 72: {73, 74},
			15110: {62}, 62: {63}, 63: {62}, 80: {81}, 81: {82}, 82: {83, 87}, 83: {84},
		},
	}
}

// cycleOthers are the issues of other milestones the walk reads.
func cycleOthers() map[int]IssueState {
	return map[int]IssueState{
		15112: {Number: 15112, Title: "[Release-1.35] Load balancer", Status: "Working"},
		31:    {Number: 31, Title: "Old fix", Closed: true, Status: "Done Issue"},
		34:    {Number: 34, Title: "[Release-1.37] Old fix", Closed: true, Status: "Done Issue"},
		61:    {Number: 61, Title: "[Release-1.37] Load balancer", Closed: true, Status: "Done Issue"},
		62:    {Number: 62, Title: "[Release-1.32] Load balancer", Closed: true, Status: "Done Issue"},
		80:    {Number: 80, Title: "Deep fix", Closed: true, Status: "Done Issue"},
		81:    {Number: 81, Title: "[Release-1.37] Deep fix", Closed: true, Status: "Done Issue"},
		82:    {Number: 82, Title: "[Release-1.36] Deep fix", Closed: true, Status: "Done Issue"},
		83:    {Number: 83, Title: "[Release-1.35] Deep fix", Closed: true, Status: "Done Issue"},
		87:    {Number: 87, Title: "[Release-1.32] Deep fix", Status: "Working"},
	}
}

// Open issues lead, each backport once under the main issue its body leads to, with the PRs to its branch; a
// closed main issue shows only its open backports and a closed backport counts no gap (cases: newCycleFixture).
func TestCheckCycles(t *testing.T) {
	reports, err := checkCycles(testContext(t), newCycleFixture(), "2026-12")
	if err == nil || len(reports) != 2 || reports[1].Err != "no milestone with that title" {
		t.Fatalf("reports %+v, err %v", reports, err)
	}

	want := `## k3s-io/k3s, 2026-12 Release Cycle

Issues: 7, backports: 15. Not in To Test or Done: 12. Open backports with no merged or open PR: 7.

- #14900 Working: Load balancer
  - PRs: #14999 merged to main
  - release-1.37 #15110 To Test: #15065 merged
  - release-1.36 #15111 Working: #15200 open
  - release-1.35 #15112 Working (other milestone): none
  - release-1.34 #60 Working: #15066 merged
  - release-1.33 #15113 Done Issue (closed): none
  - release-1.32 #62 Done Issue (closed) (other milestone): none
  - release-1.31 #63 Done Issue (closed): none
- #70 To Test: Shared fix A
  - PRs: #72 merged to main
  - release-1.36 #74 Working: none
- #71 To Test: Shared fix B
  - PRs: #72 merged to main
  - release-1.37 #73 Working: none
- #15071 To Test: DirectRouting
  - PRs: none
  - no backports
- #20 Working: Scale down
  - PRs: #21 merged to master, #22 merged to release-1.37
  - release-1.37 #23 To Test: #22 merged
  - release-1.36 #76 Working: none
- #31 Done Issue (closed) (other milestone): Old fix
  - PRs: #32 merged to main
  - release-1.36 #30 Working: #33 closed
- #40 Working: [Release-1.37] Stray
  - PRs to release-1.37: none
- #80 Done Issue (closed) (other milestone): Deep fix
  - PRs: #85 merged to main
  - release-1.33 #84 Working: #86 merged
  - release-1.32 #87 Working (other milestone): none

## rancher/rke2, 2026-12 Release Cycle

The check failed: no milestone with that title

`
	if got := RenderCycleReports(reports, false); got != want {
		t.Fatalf("got:\n%s", got)
	}
	if md := RenderCycleReports(reports, true); !strings.Contains(md,
		"  - release-1.37 [#15110](https://github.com/k3s-io/k3s/issues/15110) To Test: "+
			"[#15065](https://github.com/k3s-io/k3s/pull/15065) merged\n") {
		t.Fatalf("md:\n%s", md)
	}
}

// A failed parent lookup other than a missing number still fails the repository's report, and a 404 from
// GitHub is the missing number the walk skips.
func TestCycleParentLookupErrors(t *testing.T) {
	src := newCycleFixture()
	src.bodies[76] = "* #88888"
	reports, err := checkCycles(testContext(t), src, "2026-12")
	if err == nil || !strings.Contains(reports[0].Err, "rate limit exceeded") || len(reports[0].Issues) != 0 {
		t.Fatalf("reports %+v, err %v", reports, err)
	}

	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	if _, _, _, refErr := gh.IssueRef(testContext(t), k3sRepo, 99999); !errors.Is(refErr, errGitHubNotFound) ||
		!strings.Contains(refErr.Error(), "404 Not Found") {
		t.Fatalf("IssueRef of a missing number: %v", refErr)
	}
}
