package releasebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// CycleReport is one repository's "YYYY-MM Release Cycle" milestone: its open issues, each backport under
// its main issue. Err: the check failed.
type CycleReport struct {
	Repo, Milestone string
	Issues          []CycleIssue
	Err             string
}

// CycleIssue is an issue with its QA board status and pull requests: every PR that links a main issue,
// and for a backport the PRs to its Branch. Elsewhere: the issue is not in this milestone.
type CycleIssue struct {
	IssueState
	Branch    string
	Elsewhere bool
	Pulls     []PullState
	Backports []CycleIssue
}

// PullState is a pull request: OPEN, CLOSED or MERGED, and the branch it targets.
type PullState struct {
	Number      int
	State, Base string
}

// cycleSource is what the release cycle check reads from GitHub (gitHub; a fake in tests).
type cycleSource interface {
	parentSource
	milestone(ctx context.Context, repo, title string) (*milestoneNode, error)
	milestoneIssues(ctx context.Context, repo string, number int, openOnly bool) ([]IssueState, error)
	item(ctx context.Context, ref issueRef) (issue IssueState, pull bool, err error)
	timelinePulls(ctx context.Context, repo string, n int) ([]PullState, error)
	backportsReferencing(ctx context.Context, repo string, refs []int, open bool) ([]projectIssue, error)
}

// CheckCycles lists the month's (YYYY-MM) release cycle milestone of both products.
func (a *App) CheckCycles(ctx context.Context, month string) ([]CycleReport, error) {
	return checkCycles(ctx, a.cfg.NewGitHub(a.cfg.GitHubToken), month)
}

// checkCycles reports every repository, a failed one with its error, and returns those errors joined.
func checkCycles(ctx context.Context, src cycleSource, month string) ([]CycleReport, error) {
	title := month + " Release Cycle"

	var reports []CycleReport
	var failures []error
	for _, repo := range []string{productRepo["k3s"], productRepo["rke2"]} {
		report, reportErr := cycleReport(ctx, src, repo, title)
		if reportErr != nil {
			failures = append(failures, fmt.Errorf("%s %s: %w", repo, title, reportErr))
			report = CycleReport{Repo: repo, Milestone: title, Err: reportErr.Error()}
		}
		reports = append(reports, report)
	}

	return reports, errors.Join(failures...)
}

func cycleReport(ctx context.Context, src cycleSource, repo, title string) (CycleReport, error) {
	m, milestoneErr := src.milestone(ctx, repo, title)
	if milestoneErr != nil {
		return CycleReport{}, milestoneErr
	}
	if m == nil {
		return CycleReport{}, errors.New("no milestone with that title")
	}

	listed, issuesErr := src.milestoneIssues(ctx, repo, m.Number, false)
	if issuesErr != nil {
		return CycleReport{}, fmt.Errorf("issues: %w", issuesErr)
	}

	w := &cycleWalk{src: src, repo: repo, listed: map[int]IssueState{}, walked: map[int]bool{}, placed: map[int]bool{}}
	for _, i := range listed {
		w.listed[i.Number] = i
	}

	// the closed issues only tell which backports are in this milestone
	report := CycleReport{Repo: repo, Milestone: title}
	for _, i := range listed {
		if i.Closed || BranchOf(i.Title) != "" {
			continue
		}
		main, mainErr := w.main(ctx, i.Number)
		if mainErr != nil {
			return CycleReport{}, mainErr
		}
		report.Issues = append(report.Issues, main)
	}

	// a backport whose main issue is in another milestone is listed under that issue
	for _, i := range listed {
		if i.Closed || BranchOf(i.Title) == "" || w.placed[i.Number] {
			continue
		}
		issues, orphanErr := w.orphan(ctx, i.Number)
		if orphanErr != nil {
			return CycleReport{}, orphanErr
		}
		report.Issues = append(report.Issues, issues...)
	}

	return report, nil
}

// cycleWalk reads each issue once: listed are the milestone's, walked the main issues done, placed the
// backports listed under one.
type cycleWalk struct {
	src    cycleSource
	repo   string
	listed map[int]IssueState
	walked map[int]bool
	placed map[int]bool
}

// main is an issue with its PRs and its backports, each with the PRs to its branch: a branch's PR may
// link the backport, the main issue or a fix PR the main issue merged (k3s's monthly backport bundles).
// A closed main issue, listed for an open backport, shows only its open backports.
func (w *cycleWalk) main(ctx context.Context, n int) (CycleIssue, error) {
	w.walked[n] = true
	issue, issueErr := w.issue(ctx, n)
	if issueErr != nil {
		return CycleIssue{}, issueErr
	}

	pulls, pullsErr := w.src.timelinePulls(ctx, w.repo, n)
	if pullsErr != nil {
		return CycleIssue{}, fmt.Errorf("%s#%d: %w", w.repo, n, pullsErr)
	}
	issue.Pulls = pulls

	refs := []int{n}
	carried := slices.Clone(pulls)
	for _, p := range pulls {
		if p.State != "MERGED" {
			continue
		}
		refs = append(refs, p.Number)
		if strings.HasPrefix(p.Base, "release-") {
			continue
		}

		bundles, bundlesErr := w.src.timelinePulls(ctx, w.repo, p.Number)
		if bundlesErr != nil {
			return CycleIssue{}, fmt.Errorf("%s#%d: %w", w.repo, p.Number, bundlesErr)
		}
		carried = append(carried, bundles...)
	}

	backports, backportsErr := w.src.backportsReferencing(ctx, w.repo, refs, issue.Closed)
	if backportsErr != nil {
		return CycleIssue{}, backportsErr
	}
	for _, b := range backports {
		backport, backportErr := w.backport(ctx, b.Number, carried)
		if backportErr != nil {
			return CycleIssue{}, backportErr
		}
		issue.Backports = append(issue.Backports, backport)
	}
	slices.SortFunc(issue.Backports, func(a, b CycleIssue) int { return strings.Compare(b.Branch, a.Branch) })

	return issue, nil
}

// backport is a backport issue with the PRs to its branch, its own and those carried from its main issue.
func (w *cycleWalk) backport(ctx context.Context, n int, carried []PullState) (CycleIssue, error) {
	w.placed[n] = true
	issue, issueErr := w.issue(ctx, n)
	if issueErr != nil {
		return CycleIssue{}, issueErr
	}

	own, pullsErr := w.src.timelinePulls(ctx, w.repo, n)
	if pullsErr != nil {
		return CycleIssue{}, fmt.Errorf("%s#%d: %w", w.repo, n, pullsErr)
	}

	issue.Branch = BranchOf(issue.Title)
	for _, p := range append(own, carried...) {
		if p.Base == issue.Branch {
			issue.Pulls = appendPull(issue.Pulls, p)
		}
	}

	return issue, nil
}

// orphan lists a backport no main issue of the milestone has: under the main issue its body leads to,
// or on its own when that leads nowhere or the main issue does not reference it back.
func (w *cycleWalk) orphan(ctx context.Context, n int) ([]CycleIssue, error) {
	_, body, _, refErr := w.src.IssueRef(ctx, w.repo, n)
	if refErr != nil {
		return nil, fmt.Errorf("%s#%d: %w", w.repo, n, refErr)
	}

	parent, parentErr := resolveParent(ctx, w.src, w.repo, body)
	if parentErr != nil {
		return nil, fmt.Errorf("main issue of %s#%d: %w", w.repo, n, parentErr)
	}

	var issues []CycleIssue
	if parent != 0 && !w.walked[parent] {
		main, mainErr := w.main(ctx, parent)
		if mainErr != nil {
			return nil, mainErr
		}
		issues = append(issues, main)
	}
	if !w.placed[n] {
		alone, aloneErr := w.backport(ctx, n, nil)
		if aloneErr != nil {
			return nil, aloneErr
		}
		issues = append(issues, alone)
	}

	return issues, nil
}

// issue is a milestone issue as listed, or one of another milestone read with its board status.
func (w *cycleWalk) issue(ctx context.Context, n int) (CycleIssue, error) {
	if i, listed := w.listed[n]; listed {
		return CycleIssue{IssueState: i}, nil
	}

	i, _, itemErr := w.src.item(ctx, issueRef{Repo: w.repo, Number: n})
	if itemErr != nil {
		return CycleIssue{}, fmt.Errorf("%s#%d: %w", w.repo, n, itemErr)
	}

	return CycleIssue{IssueState: i, Elsewhere: true}, nil
}

func appendPull(pulls []PullState, p PullState) []PullState {
	if slices.ContainsFunc(pulls, func(q PullState) bool { return q.Number == p.Number }) {
		return pulls
	}

	return append(pulls, p)
}

// hasPull: a backport has an open or merged PR to its branch.
func (c *CycleIssue) hasPull() bool {
	return slices.ContainsFunc(c.Pulls, func(p PullState) bool { return p.State == "OPEN" || p.State == "MERGED" })
}

// RenderCycleReports lists each repository's release cycle: every issue with its QA board status and
// PRs, its backports under it with their PRs to their branch; links adds GitHub links (the MD).
func RenderCycleReports(reports []CycleReport, links bool) string {
	var b strings.Builder
	for i := range reports {
		writeCycle(&b, &reports[i], links)
	}

	return b.String()
}

func writeCycle(b *strings.Builder, r *CycleReport, links bool) {
	fmt.Fprintf(b, "## %s, %s\n\n", r.Repo, r.Milestone)
	if r.Err != "" {
		fmt.Fprintf(b, "The check failed: %s\n\n", r.Err)
		return
	}

	name := func(i IssueState) string { return issueName(r.Repo, i) }
	pull := func(p PullState) string { return pullName(p.Number) }
	if links {
		name = func(i IssueState) string { return issueLink(r.Repo, i) }
		pull = func(p PullState) string {
			return fmt.Sprintf("[#%d](https://github.com/%s/pull/%d)", p.Number, r.Repo, p.Number)
		}
	}

	writeCycleCounts(b, r)
	for n := range r.Issues {
		i := &r.Issues[n]
		fmt.Fprintf(b, "- %s %s: %s\n", name(i.IssueState), cycleStatus(i), i.Title)
		if i.Branch != "" {
			fmt.Fprintf(b, "  - PRs to %s: %s\n", i.Branch, cyclePulls(i.Pulls, pull, false))
			continue
		}

		fmt.Fprintf(b, "  - PRs: %s\n", cyclePulls(i.Pulls, pull, true))
		if len(i.Backports) == 0 {
			b.WriteString("  - no backports\n")
		}
		for m := range i.Backports {
			bp := &i.Backports[m]
			fmt.Fprintf(b, "  - %s %s %s: %s\n", bp.Branch, name(bp.IssueState), cycleStatus(bp),
				cyclePulls(bp.Pulls, pull, false))
		}
	}
	b.WriteString("\n")
}

// writeCycleCounts: the issues and backports listed, those not closed, in To Test or in Done, and the
// open backports with no merged or open PR to their branch.
func writeCycleCounts(b *strings.Builder, r *CycleReport) {
	var mains, backports, pending, noPR int
	count := func(c *CycleIssue) {
		if !c.Validated() {
			pending++
		}
		if c.Branch != "" && !c.Closed && !c.hasPull() {
			noPR++
		}
	}
	for i := range r.Issues {
		if r.Issues[i].Branch == "" {
			mains++
		} else {
			backports++
		}
		count(&r.Issues[i])
		for j := range r.Issues[i].Backports {
			backports++
			count(&r.Issues[i].Backports[j])
		}
	}

	fmt.Fprintf(b, "Issues: %d, backports: %d. Not in To Test or Done: %d. Open backports with no merged or "+
		"open PR: %d.\n\n", mains, backports, pending, noPR)
}

// cycleStatus is the QA board status, and whether the issue is closed or in another milestone.
func cycleStatus(c *CycleIssue) string {
	status := c.Status
	if c.Closed {
		status += " (closed)"
	}
	if c.Elsewhere {
		status += " (other milestone)"
	}

	return status
}

// cyclePulls names the PRs; main: a main issue's, with their base and without the closed ones.
func cyclePulls(pulls []PullState, pull func(PullState) string, main bool) string {
	var names []string
	for _, p := range pulls {
		switch {
		case !main:
			names = append(names, pull(p)+" "+strings.ToLower(p.State))
		case p.State != "CLOSED":
			names = append(names, pull(p)+" "+strings.ToLower(p.State)+" to "+p.Base)
		}
	}
	if len(names) == 0 {
		return "none"
	}

	return strings.Join(names, ", ")
}
