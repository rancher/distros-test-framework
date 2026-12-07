package releasebot

import (
	"context"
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
  pullRequest(number: $number) { title body closingIssuesReferences(first: 20) { nodes { number } } } } }`

// prLinks returns a pull request's title and the numbers it links: the issues it closes, then the #N and
// issue or pull URLs of its body.
func (g *gitHub) prLinks(ctx context.Context, repo string, pr int) (title string, refs []int, err error) {
	owner, name, _ := strings.Cut(repo, "/")
	var out struct {
		Repository struct {
			PullRequest *struct {
				Title                   string `json:"title"`
				Body                    string `json:"body"`
				ClosingIssuesReferences struct {
					Nodes []struct {
						Number int `json:"number"`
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
		refs = append(refs, n.Number)
	}

	return p.Title, append(refs, bodyRefs(repo, p.Body)...), nil
}

type boardItems struct {
	Nodes []struct {
		Status *struct {
			Name string `json:"name"`
		} `json:"fieldValueByName"`
	} `json:"nodes"`
}

// status is the first board status of the issue's project items, "-" when it is on no board.
func (b boardItems) status() string {
	for _, n := range b.Nodes {
		if n.Status != nil && n.Status.Name != "" {
			return n.Status.Name
		}
	}

	return "-"
}

const boardStatus = `projectItems(first: 5) { nodes { fieldValueByName(name: "Status") {
  ... on ProjectV2ItemFieldSingleSelectValue { name } } } }`

const itemQuery = `query($owner: String!, $name: String!, $number: Int!) { repository(owner: $owner, name: $name) {
  issueOrPullRequest(number: $number) { __typename ... on Issue { number title state ` + boardStatus + ` } } } }`

// item resolves a number of repo: an issue with its board status, or pull for a pull request.
func (g *gitHub) item(ctx context.Context, repo string, n int) (issue IssueState, pull, found bool, err error) {
	owner, name, _ := strings.Cut(repo, "/")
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
	vars := map[string]any{"owner": owner, "name": name, "number": n}
	if queryErr := g.graphql(ctx, itemQuery, vars, &out); queryErr != nil {
		return IssueState{}, false, false, queryErr
	}

	it := out.Repository.Item
	switch {
	case it == nil:
		return IssueState{}, false, false, nil
	case it.Type == "PullRequest":
		return IssueState{}, true, true, nil
	}

	return IssueState{Number: it.Number, Title: it.Title, Closed: it.State == "CLOSED", Status: it.Board.status()},
		false, true, nil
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
  milestones(first: 20, query: $q, states: [OPEN, CLOSED]) { nodes { title dueOn
    issues(first: 100, states: OPEN) { nodes { number title state ` + boardStatus + ` } } } } } }`

type milestoneNode struct {
	Title  string     `json:"title"`
	DueOn  *time.Time `json:"dueOn"`
	Issues struct {
		Nodes []struct {
			Number int        `json:"number"`
			Title  string     `json:"title"`
			State  string     `json:"state"`
			Board  boardItems `json:"projectItems"`
		} `json:"nodes"`
	} `json:"issues"`
}

// releaseCycle finds the "YYYY-MM Release Cycle" milestone of the month version's own milestone is due,
// with its open issues; "" when version has no milestone with a due date.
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

	for _, i := range cycle.Issues.Nodes {
		open = append(open, IssueState{Number: i.Number, Title: i.Title, Status: i.Board.status()})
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
