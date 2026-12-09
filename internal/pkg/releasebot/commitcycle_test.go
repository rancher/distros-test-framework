package releasebot

import (
	"context"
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

func (f *fakeCycleSource) IssueRef(_ context.Context, _ string, n int) (title, body string, pull bool, err error) {
	return "", f.bodies[n], false, nil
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

func (f *fakeCycleSource) closed(n int) bool {
	for _, i := range f.listed {
		if i.Number == n {
			return i.Closed
		}
	}

	return f.others[n].Closed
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
			if !open || !f.closed(n) {
				found = append(found, projectIssue{Number: n})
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
			{Number: 15071, Title: "DirectRouting", Status: "To Test"},
			{Number: 20, Title: "Scale down", Status: "Working"},
			{Number: 23, Title: "[Release-1.37] Scale down", Status: "To Test"},
			{Number: 30, Title: "[Release-1.36] Old fix", Status: "Working"},
			{Number: 40, Title: "[Release-1.37] Stray", Status: "Working"},
		},
		others: map[int]IssueState{
			15112: {Number: 15112, Title: "[Release-1.35] Load balancer", Status: "Working"},
			31:    {Number: 31, Title: "Old fix", Closed: true, Status: "Done Issue"},
			34:    {Number: 34, Title: "[Release-1.37] Old fix", Closed: true, Status: "Done Issue"},
		},
		bodies: map[int]string{30: "Backport fix for Old fix\n\n* #31", 51: "* #50"},
		pulls: map[int][]PullState{
			14900: {{Number: 14999, State: "MERGED", Base: "main"}},
			14999: {
				{Number: 15065, State: "MERGED", Base: "release-1.37"},
				{Number: 15066, State: "MERGED", Base: "release-1.34"},
			},
			15111: {{Number: 15200, State: "OPEN", Base: "release-1.36"}},
			20:    {{Number: 21, State: "MERGED", Base: "master"}, {Number: 22, State: "MERGED", Base: "release-1.37"}},
			31:    {{Number: 32, State: "MERGED", Base: "main"}, {Number: 33, State: "CLOSED", Base: "release-1.36"}},
		},
		backports: map[int][]int{14900: {15110, 15112, 15113}, 14999: {15111}, 20: {23}, 32: {30, 34}, 50: {51}},
	}
}

// Only open issues lead: an open main issue shows its closed backports too, a closed one (here for an open
// backport of the milestone) its open backports only, and a closed backport counts no missing PR. A
// branch's PR counts whether it links the backport, the main issue or a fix PR the main issue merged (a
// k3s bundle); a backport whose body leads nowhere is listed on its own; a closed PR is no PR, and a
// repository without the milestone reports its error.
func TestCheckCycles(t *testing.T) {
	reports, err := checkCycles(testContext(t), newCycleFixture(), "2026-12")
	if err == nil || len(reports) != 2 || reports[1].Err != "no milestone with that title" {
		t.Fatalf("reports %+v, err %v", reports, err)
	}

	want := `## k3s-io/k3s, 2026-12 Release Cycle

Issues: 4, backports: 7. Not in To Test or Done: 6. Open backports with no merged or open PR: 3.

- #14900 Working: Load balancer
  - PRs: #14999 merged to main
  - release-1.37 #15110 To Test: #15065 merged
  - release-1.36 #15111 Working: #15200 open
  - release-1.35 #15112 Working (other milestone): none
  - release-1.33 #15113 Done Issue (closed): none
- #15071 To Test: DirectRouting
  - PRs: none
  - no backports
- #20 Working: Scale down
  - PRs: #21 merged to master, #22 merged to release-1.37
  - release-1.37 #23 To Test: #22 merged
- #31 Done Issue (closed) (other milestone): Old fix
  - PRs: #32 merged to main
  - release-1.36 #30 Working: #33 closed
- #40 Working: [Release-1.37] Stray
  - PRs to release-1.37: none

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
