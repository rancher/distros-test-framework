package releasebot

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// CommitReport is the Qase K3SRKE2-177 check of one RC: the changes since the GA before it, each with
// the issues it links and their board status, plus the release cycle's open issues. Err: it failed.
type CommitReport struct {
	Product, RC, GA string
	Changes         []Change
	Milestone       string
	OpenIssues      []IssueState
	Err             string
}

// Change is one merged pull request between the GA and the RC, or a commit no merged PR holds (Number 0).
// Uncovered are the PRs a backport bundle carries that link no issue.
type Change struct {
	Number    int
	Commit    string
	Title     string
	Issues    []IssueState
	Uncovered []int
	CIOnly    bool
}

// IssueState is an issue with its state and its status on its repository's QA board. Missing: the
// number does not exist (status "not found").
type IssueState struct {
	Repo    string
	Number  int
	Title   string
	Closed  bool
	Status  string
	Missing bool
}

// issueRef is an issue or pull request a PR links, in its own repository.
type issueRef struct {
	Repo   string
	Number int
}

// Validated: QA tracks the issue, it is closed, ready to test or done.
func (i IssueState) Validated() bool {
	return i.Closed || i.Status == "To Test" || strings.HasPrefix(i.Status, "Done")
}

// Gaps are the reasons the change needs QA's attention; none for a CI-only change or one whose every
// linked issue is validated and whose carried PRs all link one.
func (c *Change) Gaps() []string {
	if c.CIOnly {
		return nil
	}
	if c.Number == 0 {
		return []string{"no pull request"}
	}
	if len(c.Issues) == 0 && len(c.Uncovered) == 0 {
		return []string{"no issue"}
	}

	var gaps []string
	for _, i := range c.Issues {
		if !i.Validated() {
			gaps = append(gaps, fmt.Sprintf("#%d %s", i.Number, i.Status))
		}
	}
	for _, pr := range c.Uncovered {
		gaps = append(gaps, fmt.Sprintf("#%d has no issue", pr))
	}

	return gaps
}

// commitSource is what the check reads from GitHub (gitHub; a fake in tests).
type commitSource interface {
	LatestGA(ctx context.Context, product, rc string) (version, note string, err error)
	compareCommits(ctx context.Context, repo, base, head string) ([]compareCommit, error)
	mergedPull(ctx context.Context, repo, commit string) (int, error)
	prLinks(ctx context.Context, repo string, pr int) (title string, refs []issueRef, err error)
	item(ctx context.Context, ref issueRef) (issue IssueState, pull bool, err error)
	prFileNames(ctx context.Context, repo string, pr int) (names []string, more bool, err error)
	releaseCycle(ctx context.Context, repo, version string) (milestone string, open []IssueState, err error)
}

// CheckCommits runs the K3SRKE2-177 check for every RC of req (the token needs read:project).
func (a *App) CheckCommits(ctx context.Context, req Request) ([]CommitReport, error) {
	return checkCommits(ctx, a.cfg.NewGitHub(a.cfg.GitHubToken), req)
}

// checkCommits reports every RC, a failed one with its error, and returns those errors joined.
func checkCommits(ctx context.Context, src commitSource, req Request) ([]CommitReport, error) {
	var reports []CommitReport
	var failures []error
	for _, rc := range append(append([]string{}, req.K3s...), req.RKE2...) {
		product := "k3s"
		if strings.Contains(rc, "+rke2") {
			product = "rke2"
		}

		report, reportErr := commitReport(ctx, src, product, rc)
		if reportErr != nil {
			failures = append(failures, fmt.Errorf("commit check of %s: %w", rc, reportErr))
			report = CommitReport{Product: product, RC: rc, Err: reportErr.Error()}
		}
		reports = append(reports, report)
	}

	return reports, errors.Join(failures...)
}

func commitReport(ctx context.Context, src commitSource, product, rc string) (CommitReport, error) {
	repo := productRepo[product]
	ga, _, gaErr := src.LatestGA(ctx, product, rc)
	if gaErr != nil {
		return CommitReport{}, gaErr
	}

	commits, compareErr := src.compareCommits(ctx, repo, ga, rc)
	if compareErr != nil {
		return CommitReport{}, fmt.Errorf("compare %s...%s: %w", ga, rc, compareErr)
	}

	changes, changesErr := collectChanges(ctx, src, repo, commits)
	if changesErr != nil {
		return CommitReport{}, changesErr
	}

	milestone, open, cycleErr := src.releaseCycle(ctx, repo, rcVersion.ReplaceAllString(rc, ""))
	if cycleErr != nil {
		return CommitReport{}, fmt.Errorf("release cycle of %s: %w", rc, cycleErr)
	}

	return CommitReport{Product: product, RC: rc, GA: ga, Changes: changes, Milestone: milestone, OpenIssues: open}, nil
}

var rcVersion = regexp.MustCompile(`-rc\d+`)

// collectChanges groups the commits by merged pull request, in the order the range first shows them.
func collectChanges(ctx context.Context, src commitSource, repo string, commits []compareCommit) ([]Change, error) {
	seen := map[int]bool{}

	var changes []Change
	for _, c := range commits {
		pr, pullErr := src.mergedPull(ctx, repo, c.SHA)
		if pullErr != nil {
			return nil, fmt.Errorf("pull request of %s: %w", c.SHA, pullErr)
		}
		if pr != 0 && seen[pr] {
			continue
		}
		seen[pr] = pr != 0

		change := Change{Number: pr, Commit: c.SHA[:min(12, len(c.SHA))], Title: firstLine(c.Commit.Message)}
		if pr != 0 {
			describeErr := describePR(ctx, src, repo, &change)
			if describeErr != nil {
				return nil, fmt.Errorf("%s#%d: %w", repo, pr, describeErr)
			}
		}
		changes = append(changes, change)
	}

	return changes, nil
}

func describePR(ctx context.Context, src commitSource, repo string, change *Change) error {
	title, refs, linksErr := src.prLinks(ctx, repo, change.Number)
	if linksErr != nil {
		return linksErr
	}
	change.Title = title

	issues, uncovered, issuesErr := linkedIssues(ctx, src, repo, change.Number, refs)
	if issuesErr != nil {
		return issuesErr
	}
	change.Issues, change.Uncovered = issues, uncovered

	ciOnly, filesErr := ciOnlyPR(ctx, src, repo, change.Number)
	if filesErr != nil {
		return filesErr
	}
	change.CIOnly = ciOnly

	return nil
}

// ciOnlyPR: every file the PR changes builds, tests or documents the product.
func ciOnlyPR(ctx context.Context, src commitSource, repo string, pr int) (bool, error) {
	names, more, filesErr := src.prFileNames(ctx, repo, pr)
	if filesErr != nil {
		return false, filesErr
	}

	return !more && len(names) > 0 && allCIPaths(names), nil
}

// linkedIssues resolves a PR's references to issues. A PR with no issue of its own that links other PRs
// (a backport bundle) gets the issues of those that ship product code; uncovered are those with none.
func linkedIssues(ctx context.Context, src commitSource, repo string, self int, refs []issueRef) (
	issues []IssueState, uncovered []int, err error,
) {
	r := &refResolver{src: src, repo: repo, seen: map[issueRef]resolvedRef{{Repo: repo, Number: self}: {pull: true}}}
	direct, pulls, resolveErr := r.resolve(ctx, refs)
	if resolveErr != nil || anyFound(direct) {
		return direct, nil, resolveErr
	}

	issues = direct
	followed := map[int]bool{self: true}
	for _, pr := range pulls {
		if followed[pr] {
			continue
		}
		followed[pr] = true

		// a CI, test or docs PR needs no issue, so its issues add no gap either
		ciOnly, filesErr := ciOnlyPR(ctx, src, repo, pr)
		if filesErr != nil {
			return nil, nil, fmt.Errorf("%s#%d: %w", repo, pr, filesErr)
		}
		if ciOnly {
			continue
		}

		_, inner, linksErr := src.prLinks(ctx, repo, pr)
		if linksErr != nil {
			return nil, nil, fmt.Errorf("%s#%d: %w", repo, pr, linksErr)
		}

		carried, _, innerErr := r.resolve(ctx, inner)
		if innerErr != nil {
			return nil, nil, innerErr
		}
		issues = appendNew(issues, carried...)
		if !anyFound(carried) {
			uncovered = append(uncovered, pr)
		}
	}

	return issues, uncovered, nil
}

type resolvedRef struct {
	issue IssueState
	pull  bool
}

// refResolver reads each reference once, so an issue two PRs share counts for both.
type refResolver struct {
	src  commitSource
	repo string
	seen map[issueRef]resolvedRef
}

// resolve sorts references into issues and pull requests; only pulls of repo are followed later.
func (r *refResolver) resolve(ctx context.Context, refs []issueRef) (issues []IssueState, pulls []int, err error) {
	for _, ref := range refs {
		res, known := r.seen[ref]
		if !known {
			issue, pull, itemErr := r.src.item(ctx, ref)
			if itemErr != nil {
				return nil, nil, fmt.Errorf("%s#%d: %w", ref.Repo, ref.Number, itemErr)
			}
			res = resolvedRef{issue: issue, pull: pull}
			r.seen[ref] = res
		}

		switch {
		case res.pull && ref.Repo == r.repo:
			pulls = append(pulls, ref.Number)
		case !res.pull:
			issues = appendNew(issues, res.issue)
		}
	}

	return issues, pulls, nil
}

// anyFound: at least one of the issues exists (a wrong number alone is not an issue of the PR).
func anyFound(issues []IssueState) bool {
	for _, i := range issues {
		if !i.Missing {
			return true
		}
	}

	return false
}

// appendNew adds the issues not listed yet, by repository and number.
func appendNew(issues []IssueState, more ...IssueState) []IssueState {
	for _, m := range more {
		listed := false
		for _, i := range issues {
			listed = listed || (i.Repo == m.Repo && i.Number == m.Number)
		}
		if !listed {
			issues = append(issues, m)
		}
	}

	return issues
}

// ciPath: files that build, test or document the product without shipping in it.
var ciPath = regexp.MustCompile(`^(\.github/|tests?/|docs?/|updatecli/|\.drone|\.golangci|Vagrantfile)|_test\.go$|\.md$`)

func allCIPaths(names []string) bool {
	for _, n := range names {
		if !ciPath.MatchString(n) {
			return false
		}
	}

	return true
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}

// bodyRefs are the numbers a PR body points at in its own repository: #N and issue or pull URLs.
func bodyRefs(repo, body string) []int {
	re := regexp.MustCompile(`(?:github\.com/` + regexp.QuoteMeta(repo) + `/(?:issues|pull)/|(?:^|[\s(*])#)(\d+)\b`)

	var refs []int
	for _, m := range re.FindAllStringSubmatch(body, -1) {
		var n int
		if _, scanErr := fmt.Sscan(m[1], &n); scanErr == nil {
			refs = append(refs, n)
		}
	}

	return refs
}

// compareURL is the compare page of a range, for the report.
func compareURL(repo, base, head string) string {
	return fmt.Sprintf("https://github.com/%s/compare/%s...%s", repo, url.PathEscape(base), url.PathEscape(head))
}
