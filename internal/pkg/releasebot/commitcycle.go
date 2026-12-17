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
	backportsReferencing(ctx context.Context, repo string, refs []int) ([]projectIssue, error)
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

	w := &cycleWalk{
		src: src, repo: repo, listed: map[int]IssueState{}, mains: map[int]int{}, carried: map[int][]PullState{},
		placed: map[int]bool{},
	}
	for _, i := range listed {
		w.listed[i.Number] = i
	}

	// the closed issues only tell which backports are in this milestone
	for _, i := range listed {
		if i.Closed || BranchOf(i.Title) != "" {
			continue
		}
		if mainErr := w.main(ctx, i.Number); mainErr != nil {
			return CycleReport{}, mainErr
		}
	}

	// a backport no main issue reached is listed under the one its body leads to
	for _, i := range listed {
		if i.Closed || BranchOf(i.Title) == "" || w.placed[i.Number] {
			continue
		}
		if orphanErr := w.orphan(ctx, i.Number); orphanErr != nil {
			return CycleReport{}, orphanErr
		}
	}

	return CycleReport{Repo: repo, Milestone: title, Issues: w.issues}, nil
}

// cycleWalk builds the report: issues in order, mains each main issue's index there and carried the PRs
// its backports may get theirs from, placed the backports listed, so each one is listed once.
type cycleWalk struct {
	src     cycleSource
	repo    string
	listed  map[int]IssueState
	issues  []CycleIssue
	mains   map[int]int
	carried map[int][]PullState
	placed  map[int]bool
}

// main lists an issue, its PRs and its backports with the PRs to their branch (linking the backport, the main
// issue or a fix PR it merged: k3s bundles); a closed main issue shows only its open backports.
func (w *cycleWalk) main(ctx context.Context, n int) error {
	issue, issueErr := w.issue(ctx, n)
	if issueErr != nil {
		return issueErr
	}

	pulls, pullsErr := w.src.timelinePulls(ctx, w.repo, n)
	if pullsErr != nil {
		return fmt.Errorf("%s#%d: %w", w.repo, n, pullsErr)
	}
	issue.Pulls = pulls

	var merged []int
	carried := slices.Clone(pulls)
	for _, p := range pulls {
		if p.State != "MERGED" {
			continue
		}
		merged = append(merged, p.Number)
		if strings.HasPrefix(p.Base, "release-") {
			continue
		}

		bundles, bundlesErr := w.src.timelinePulls(ctx, w.repo, p.Number)
		if bundlesErr != nil {
			return fmt.Errorf("%s#%d: %w", w.repo, p.Number, bundlesErr)
		}
		carried = append(carried, bundles...)
	}

	backports, backportsErr := backportsOf(ctx, w.src, w.repo, n, merged)
	if backportsErr != nil {
		return backportsErr
	}
	w.mains[n], w.carried[n] = len(w.issues), carried
	w.issues = append(w.issues, issue)
	for i := range backports {
		if w.placed[backports[i].Number] || (issue.Closed && backports[i].State != "OPEN") {
			continue
		}

		if attachErr := w.attach(ctx, n, backports[i].Number); attachErr != nil {
			return attachErr
		}
	}

	return nil
}

// Follow nested backports through closed issues and merged PRs. A shared PR can link
// unrelated backports, so check each parent before following its descendants.
func backportsOf(ctx context.Context, src cycleSource, repo string, main int, merged []int) ([]projectIssue, error) {
	refs := append([]int{main}, merged...)
	seen := map[int]bool{}
	for _, ref := range refs {
		seen[ref] = true
	}

	var found []projectIssue
	for len(refs) > 0 {
		batch, batchErr := src.backportsReferencing(ctx, repo, refs)
		if batchErr != nil {
			return nil, batchErr
		}

		refs = nil
		for _, b := range batch {
			if seen[b.Number] {
				continue
			}
			seen[b.Number] = true

			parent, parentErr := backportParent(ctx, src, repo, b.Number, b.Body)
			if parentErr != nil {
				return nil, parentErr
			}
			if parent != 0 && parent != main {
				continue
			}

			found = append(found, b)
			refs = append(refs, b.Number)

			pulls, err := src.timelinePulls(ctx, repo, b.Number)
			if err != nil {
				return nil, fmt.Errorf("backport %s#%d: %w", repo, b.Number, err)
			}
			for _, p := range pulls {
				if p.State == "MERGED" && !seen[p.Number] {
					seen[p.Number] = true
					refs = append(refs, p.Number)
				}
			}
		}
	}

	return found, nil
}

// An unresolved parent cannot rule out a backport when deciding whether a main issue can close.
func backportParent(ctx context.Context, src parentSource, repo string, n int, body string) (int, error) {
	parent, parentErr := resolveParent(ctx, src, repo, body)
	if errors.Is(parentErr, errForeignParent) || errors.Is(parentErr, errAmbiguousParent) ||
		errors.Is(parentErr, errGitHubNotFound) || errors.Is(parentErr, errGraphQLNotFound) {
		return 0, nil
	}
	if parentErr != nil {
		return 0, fmt.Errorf("main issue of %s#%d: %w", repo, n, parentErr)
	}

	return parent, nil
}

// attach lists backport n under main issue main with the PRs to its branch, its own and those carried from
// the main issue.
func (w *cycleWalk) attach(ctx context.Context, main, n int) error {
	backport, backportErr := w.backport(ctx, n, w.carried[main])
	if backportErr != nil {
		return backportErr
	}

	issue := &w.issues[w.mains[main]]
	issue.Backports = append(issue.Backports, backport)
	slices.SortFunc(issue.Backports, func(a, b CycleIssue) int { return strings.Compare(b.Branch, a.Branch) })

	return nil
}

// backport is a backport issue with the PRs to its branch, its own and carried.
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

// orphan lists a backport no main issue reached (a chain: k3s#14753 names the backport #14749) under the
// main issue its body leads to, with that issue's PRs, or on its own when the body leads nowhere.
func (w *cycleWalk) orphan(ctx context.Context, n int) error {
	_, body, _, refErr := w.src.IssueRef(ctx, w.repo, n)
	if refErr != nil {
		return fmt.Errorf("%s#%d: %w", w.repo, n, refErr)
	}

	parent, parentErr := backportParent(ctx, w.src, w.repo, n, body)
	if parentErr != nil {
		return parentErr
	}
	if parent == 0 {
		alone, aloneErr := w.backport(ctx, n, nil)
		if aloneErr != nil {
			return aloneErr
		}
		w.issues = append(w.issues, alone)

		return nil
	}

	if _, walked := w.mains[parent]; !walked {
		if mainErr := w.main(ctx, parent); mainErr != nil {
			return mainErr
		}
	}
	if w.placed[n] {
		return nil
	}

	return w.attach(ctx, parent, n)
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
