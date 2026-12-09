package releasebot

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

type compareCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
	} `json:"commit"`
}

// compareCommits lists the commits of base...head, oldest first; the compare API pages them 100 at a time.
func (g *gitHub) compareCommits(ctx context.Context, repo, base, head string) ([]compareCommit, error) {
	var all []compareCommit
	for page := 1; ; page++ {
		var out struct {
			TotalCommits int             `json:"total_commits"`
			Commits      []compareCommit `json:"commits"`
		}
		path := fmt.Sprintf("/repos/%s/compare/%s...%s?per_page=100&page=%d", repo, url.PathEscape(base),
			url.PathEscape(head), page)
		if _, getErr := g.getJSON(ctx, path, &out); getErr != nil {
			return nil, getErr
		}

		all = append(all, out.Commits...)
		if len(out.Commits) < 100 || len(all) >= out.TotalCommits {
			return all, nil
		}
	}
}

// mergedPull is the number of the merged pull request that holds commit, 0 when none does.
func (g *gitHub) mergedPull(ctx context.Context, repo, commit string) (int, error) {
	var pulls []struct {
		Number   int     `json:"number"`
		MergedAt *string `json:"merged_at"`
	}
	if _, getErr := g.getJSON(ctx, "/repos/"+repo+"/commits/"+commit+"/pulls", &pulls); getErr != nil {
		return 0, getErr
	}
	for _, p := range pulls {
		if p.MergedAt != nil {
			return p.Number, nil
		}
	}

	return 0, nil
}

const prLinksQuery = `query($owner: String!, $name: String!, $number: Int!) { repository(owner: $owner, name: $name) {
  pullRequest(number: $number) { title body
    closingIssuesReferences(first: 20) { nodes { number repository { nameWithOwner } } } } } }`

// prLinks returns a pull request's title and what it links: the issues it closes, in any repository,
// then the #N and issue or pull URLs of its body in its own.
func (g *gitHub) prLinks(ctx context.Context, repo string, pr int) (title string, refs []issueRef, err error) {
	owner, name, _ := strings.Cut(repo, "/")
	var out struct {
		Repository struct {
			PullRequest *struct {
				Title                   string `json:"title"`
				Body                    string `json:"body"`
				ClosingIssuesReferences struct {
					Nodes []struct {
						Number     int `json:"number"`
						Repository struct {
							NameWithOwner string `json:"nameWithOwner"`
						} `json:"repository"`
					} `json:"nodes"`
				} `json:"closingIssuesReferences"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": owner, "name": name, "number": pr}
	if queryErr := g.graphql(ctx, prLinksQuery, vars, &out); queryErr != nil {
		return "", nil, queryErr
	}

	p := out.Repository.PullRequest
	if p == nil {
		return "", nil, nil
	}
	for _, n := range p.ClosingIssuesReferences.Nodes {
		refs = append(refs, issueRef{Repo: n.Repository.NameWithOwner, Number: n.Number})
	}
	for _, n := range bodyRefs(repo, p.Body) {
		refs = append(refs, issueRef{Repo: repo, Number: n})
	}

	return p.Title, refs, nil
}

// qaBoards are the QA projects per repository, as the bump mode reads them (bumpProjects).
var qaBoards = map[string]struct {
	org    string
	number int
}{"k3s-io/k3s": {"k3s-io", 6}, "rancher/rke2": {"rancher", 31}}

type boardItems struct {
	Nodes []struct {
		Project struct {
			Number int `json:"number"`
			Owner  struct {
				Login string `json:"login"`
			} `json:"owner"`
		} `json:"project"`
		Status *struct {
			Name string `json:"name"`
		} `json:"fieldValueByName"`
	} `json:"nodes"`
}

// status is the issue's status on its repository's QA board, "-" when it is not there or the repository
// has no QA board: another project's Done never validates an open issue.
func (b boardItems) status(repo string) string {
	board, known := qaBoards[repo]
	if !known {
		return "-"
	}
	for _, n := range b.Nodes {
		if n.Project.Number != board.number || n.Project.Owner.Login != board.org {
			continue
		}
		if n.Status != nil && n.Status.Name != "" {
			return n.Status.Name
		}
	}

	return "-"
}

const boardStatus = `projectItems(first: 10) { nodes { project { number owner { ... on Organization { login } } }
  fieldValueByName(name: "Status") { ... on ProjectV2ItemFieldSingleSelectValue { name } } } }`

const itemQuery = `query($owner: String!, $name: String!, $number: Int!) { repository(owner: $owner, name: $name) {
  issueOrPullRequest(number: $number) { __typename ... on Issue { number title state ` + boardStatus + ` } } } }`

// item resolves a reference: an issue with its QA board status, or pull for a pull request. A number
// GitHub does not have is an issue in status "not found", so it shows as a gap instead of failing.
func (g *gitHub) item(ctx context.Context, ref issueRef) (issue IssueState, pull bool, err error) {
	owner, name, _ := strings.Cut(ref.Repo, "/")
	var out struct {
		Repository struct {
			Item *struct {
				Type   string     `json:"__typename"`
				Number int        `json:"number"`
				Title  string     `json:"title"`
				State  string     `json:"state"`
				Board  boardItems `json:"projectItems"`
			} `json:"issueOrPullRequest"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": owner, "name": name, "number": ref.Number}
	queryErr := g.graphql(ctx, itemQuery, vars, &out)
	if errors.Is(queryErr, errGraphQLNotFound) || (queryErr == nil && out.Repository.Item == nil) {
		return IssueState{Repo: ref.Repo, Number: ref.Number, Status: "not found", Missing: true}, false, nil
	}
	if queryErr != nil {
		return IssueState{}, false, queryErr
	}

	it := out.Repository.Item
	if it.Type == "PullRequest" {
		return IssueState{}, true, nil
	}

	return IssueState{
		Repo: ref.Repo, Number: it.Number, Title: it.Title, Closed: it.State == "CLOSED",
		Status: it.Board.status(ref.Repo),
	}, false, nil
}

// prFileNames lists a pull request's changed files; more reports a second page (over 100 files).
func (g *gitHub) prFileNames(ctx context.Context, repo string, pr int) (names []string, more bool, err error) {
	var files []struct {
		Filename string `json:"filename"`
	}
	more, getErr := g.getJSON(ctx, fmt.Sprintf("/repos/%s/pulls/%d/files?per_page=100", repo, pr), &files)
	if getErr != nil {
		return nil, false, getErr
	}
	for _, f := range files {
		names = append(names, f.Filename)
	}

	return names, more, nil
}

const milestonesQuery = `query($owner: String!, $name: String!, $q: String!) { repository(owner: $owner, name: $name) {
  milestones(first: 20, query: $q, states: [OPEN, CLOSED]) { nodes { number title dueOn } } } }`

const milestoneIssuesQuery = `query($owner: String!, $name: String!, $number: Int!, $after: String,
  $states: [IssueState!]) { repository(owner: $owner, name: $name) { milestone(number: $number) {
    issues(first: 100, after: $after, states: $states) { pageInfo { hasNextPage endCursor }
      nodes { number title state ` + boardStatus + ` } } } } }`

type milestoneNode struct {
	Number int        `json:"number"`
	Title  string     `json:"title"`
	DueOn  *time.Time `json:"dueOn"`
}

// releaseCycle finds the "YYYY-MM Release Cycle" milestone of the month version's own milestone is due,
// with all its open issues; "" when version has no milestone with a due date.
func (g *gitHub) releaseCycle(ctx context.Context, repo, version string) (milestone string, open []IssueState, err error) {
	own, ownErr := g.milestone(ctx, repo, version)
	if ownErr != nil || own == nil || own.DueOn == nil {
		return "", nil, ownErr
	}

	cycleTitle := own.DueOn.UTC().Format("2006-01") + " Release Cycle"
	cycle, cycleErr := g.milestone(ctx, repo, cycleTitle)
	if cycleErr != nil || cycle == nil {
		return "", nil, cycleErr
	}

	open, issuesErr := g.milestoneIssues(ctx, repo, cycle.Number, true)
	if issuesErr != nil {
		return "", nil, fmt.Errorf("issues of %q: %w", cycleTitle, issuesErr)
	}

	return cycleTitle, open, nil
}

// milestone is the milestone titled exactly title, nil when none is.
func (g *gitHub) milestone(ctx context.Context, repo, title string) (*milestoneNode, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var out struct {
		Repository struct {
			Milestones struct {
				Nodes []milestoneNode `json:"nodes"`
			} `json:"milestones"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": owner, "name": name, "q": title}
	if queryErr := g.graphql(ctx, milestonesQuery, vars, &out); queryErr != nil {
		return nil, fmt.Errorf("milestone %q: %w", title, queryErr)
	}

	for i := range out.Repository.Milestones.Nodes {
		if out.Repository.Milestones.Nodes[i].Title == title {
			return &out.Repository.Milestones.Nodes[i], nil
		}
	}

	return nil, nil
}

// milestoneIssues pages through every issue of a milestone, only the open ones when openOnly.
func (g *gitHub) milestoneIssues(ctx context.Context, repo string, number int, openOnly bool) ([]IssueState, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var states any
	if openOnly {
		states = []string{"OPEN"}
	}

	var issues []IssueState
	after := ""
	for {
		var out struct {
			Repository struct {
				Milestone struct {
					Issues struct {
						PageInfo pageInfo `json:"pageInfo"`
						Nodes    []struct {
							Number int        `json:"number"`
							Title  string     `json:"title"`
							State  string     `json:"state"`
							Board  boardItems `json:"projectItems"`
						} `json:"nodes"`
					} `json:"issues"`
				} `json:"milestone"`
			} `json:"repository"`
		}
		vars := map[string]any{"owner": owner, "name": name, "number": number, "after": nullable(after), "states": states}
		if queryErr := g.graphql(ctx, milestoneIssuesQuery, vars, &out); queryErr != nil {
			return nil, queryErr
		}

		page := out.Repository.Milestone.Issues
		for _, i := range page.Nodes {
			issues = append(issues, IssueState{
				Repo: repo, Number: i.Number, Title: i.Title, Closed: i.State == "CLOSED", Status: i.Board.status(repo),
			})
		}
		if !page.PageInfo.HasNextPage {
			return issues, nil
		}
		after = page.PageInfo.EndCursor
	}
}

// timelinePulls are the pull requests of repo that reference, close or connect issue or pull request n.
func (g *gitHub) timelinePulls(ctx context.Context, repo string, n int) ([]PullState, error) {
	nodes, nodesErr := g.issueTimelinePRs(ctx, repo, n)
	if nodesErr != nil {
		return nil, nodesErr
	}

	var pulls []PullState
	for _, node := range nodes {
		p := node.Source
		if p == nil {
			p = node.Subject
		}
		if p == nil || p.Number == 0 || p.Repository.NameWithOwner != repo {
			continue
		}
		pulls = appendPull(pulls, PullState{Number: p.Number, State: p.State, Base: p.BaseRefName})
	}

	return pulls, nil
}
