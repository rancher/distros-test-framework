package releasebot

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// CommitReport is the Qase K3SRKE2-177 check of one RC: the changes since the GA before it, each with
// the issues it links and their board status, plus the release cycle's open issues.
type CommitReport struct {
	Product, RC, GA string
	Changes         []Change
	Milestone       string
	OpenIssues      []IssueState
}

// Change is one merged pull request between the GA and the RC, or a commit no merged PR holds (Number 0).
type Change struct {
	Number int
	Commit string
	Title  string
	Issues []IssueState
	CIOnly bool
}

// IssueState is an issue with its state and its status on the project board.
type IssueState struct {
	Number int
	Title  string
	Closed bool
	Status string
}

// Validated: QA tracks the issue, it is closed, ready to test or done.
func (i IssueState) Validated() bool {
	return i.Closed || i.Status == "To Test" || strings.HasPrefix(i.Status, "Done")
}

// Gaps are the reasons the change needs QA's attention; none for a CI-only change or one whose every
// linked issue is validated.
func (c Change) Gaps() []string {
	if c.CIOnly {
		return nil
	}
	if c.Number == 0 {
		return []string{"no pull request"}
	}
	if len(c.Issues) == 0 {
		return []string{"no issue"}
	}

	var gaps []string
	for _, i := range c.Issues {
		if !i.Validated() {
			gaps = append(gaps, fmt.Sprintf("#%d %s", i.Number, i.Status))
		}
	}

	return gaps
}

// commitSource is what the check reads from GitHub (gitHub; a fake in tests).
type commitSource interface {
	LatestGA(ctx context.Context, product, rc string) (version, note string, err error)
	compareCommits(ctx context.Context, repo, base, head string) ([]compareCommit, error)
	mergedPull(ctx context.Context, repo, commit string) (int, error)
	prLinks(ctx context.Context, repo string, pr int) (title string, refs []int, err error)
	item(ctx context.Context, repo string, n int) (issue IssueState, pull, found bool, err error)
	prFileNames(ctx context.Context, repo string, pr int) (names []string, more bool, err error)
	releaseCycle(ctx context.Context, repo, version string) (milestone string, open []IssueState, err error)
}

// CheckCommits runs the K3SRKE2-177 check for every RC of req (the token needs read:project).
func (a *App) CheckCommits(ctx context.Context, req Request) ([]CommitReport, error) {
	gh := a.cfg.NewGitHub(a.cfg.GitHubToken)

	var reports []CommitReport
	for _, rc := range append(append([]string{}, req.K3s...), req.RKE2...) {
		product := "k3s"
		if strings.Contains(rc, "+rke2") {
			product = "rke2"
		}

		report, reportErr := commitReport(ctx, gh, product, rc)
		if reportErr != nil {
			return nil, fmt.Errorf("commit check of %s: %w", rc, reportErr)
		}
		reports = append(reports, report)
	}

	return reports, nil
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

	issues, issuesErr := linkedIssues(ctx, src, repo, change.Number, refs)
	if issuesErr != nil {
		return issuesErr
	}
	change.Issues = issues

	names, more, filesErr := src.prFileNames(ctx, repo, change.Number)
	if filesErr != nil {
		return filesErr
	}
	change.CIOnly = !more && len(names) > 0 && allCIPaths(names)

	return nil
}

// linkedIssues resolves a PR's references to issues. A PR that links only other PRs (a backport bundle)
// gets the issues those PRs link instead.
func linkedIssues(ctx context.Context, src commitSource, repo string, self int, refs []int) ([]IssueState, error) {
	seen := map[int]bool{self: true}
	issues, pulls, resolveErr := resolveRefs(ctx, src, repo, refs, seen)
	if resolveErr != nil || len(issues) > 0 {
		return issues, resolveErr
	}

	for _, pr := range pulls {
		_, inner, linksErr := src.prLinks(ctx, repo, pr)
		if linksErr != nil {
			return nil, fmt.Errorf("%s#%d: %w", repo, pr, linksErr)
		}

		carried, _, innerErr := resolveRefs(ctx, src, repo, inner, seen)
		if innerErr != nil {
			return nil, innerErr
		}
		issues = append(issues, carried...)
	}

	return issues, nil
}

func resolveRefs(ctx context.Context, src commitSource, repo string, refs []int, seen map[int]bool) (
	issues []IssueState, pulls []int, err error,
) {
	for _, n := range refs {
		if seen[n] {
			continue
		}
		seen[n] = true

		issue, pull, found, itemErr := src.item(ctx, repo, n)
		if itemErr != nil {
			return nil, nil, fmt.Errorf("%s#%d: %w", repo, n, itemErr)
		}
		switch {
		case !found:
		case pull:
			pulls = append(pulls, n)
		default:
			issues = append(issues, issue)
		}
	}

	return issues, pulls, nil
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
