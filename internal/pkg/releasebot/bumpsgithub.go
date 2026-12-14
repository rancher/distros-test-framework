package releasebot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// The bump mode's reads: a project's "To Test" issues (needs a token with read:project), the merged
// PRs of an issue, their files, and whether a tag holds a commit.

// projectIssue is an issue a project shows as "To Test".
type projectIssue struct {
	Repo, Title, URL, Body, State string
	Number                        int
}

const toTestQuery = `query($org: String!, $number: Int!, $after: String) {
  organization(login: $org) { projectV2(number: $number) {
    items(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes {
      fieldValueByName(name: "Status") { ... on ProjectV2ItemFieldSingleSelectValue { name } }
      content { ... on Issue { number title url body state repository { nameWithOwner } } } } } } } }`

// toTestPage is one page of toTestQuery's answer.
type toTestPage struct {
	Organization struct {
		ProjectV2 *struct {
			Items struct {
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []struct {
					Status *struct {
						Name string `json:"name"`
					} `json:"fieldValueByName"`
					Content struct {
						Number     int    `json:"number"`
						Title      string `json:"title"`
						URL        string `json:"url"`
						Body       string `json:"body"`
						State      string `json:"state"`
						Repository struct {
							NameWithOwner string `json:"nameWithOwner"`
						} `json:"repository"`
					} `json:"content"`
				} `json:"nodes"`
			} `json:"items"`
		} `json:"projectV2"`
	} `json:"organization"`
}

// ToTestIssues lists the issues of an organization project whose Status is "To Test".
func (g *gitHub) ToTestIssues(ctx context.Context, org string, number int) ([]projectIssue, error) {
	var issues []projectIssue
	after := ""
	for {
		var page toTestPage
		vars := map[string]any{"org": org, "number": number}
		if after != "" {
			vars["after"] = after
		}
		if queryErr := g.graphql(ctx, toTestQuery, vars, &page); queryErr != nil {
			return nil, fmt.Errorf("project %s/%d: %w", org, number, queryErr)
		}
		project := page.Organization.ProjectV2
		if project == nil {
			return nil, fmt.Errorf("project %s/%d not found (does the token have read:project?)", org, number)
		}

		for _, n := range project.Items.Nodes {
			if n.Status == nil || n.Status.Name != "To Test" || n.Content.Number == 0 {
				continue
			}
			c := n.Content
			issues = append(issues, projectIssue{
				Repo: c.Repository.NameWithOwner, Number: c.Number, Title: c.Title, URL: c.URL, Body: c.Body, State: c.State,
			})
		}
		if !project.Items.PageInfo.HasNextPage {
			return issues, nil
		}
		after = project.Items.PageInfo.EndCursor
	}
}

const timelinePRsFields = `timelineItems(first: 100, after: $after, itemTypes: [CROSS_REFERENCED_EVENT, CONNECTED_EVENT]) {
  pageInfo { hasNextPage endCursor } nodes {
  ... on CrossReferencedEvent { source { ... on PullRequest { number state merged baseRefName
    mergeCommit { oid } repository { nameWithOwner } } } }
  ... on ConnectedEvent { subject { ... on PullRequest { number state merged baseRefName
    mergeCommit { oid } repository { nameWithOwner } } } } } }`

const issuePRsQuery = `query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) { issueOrPullRequest(number: $number) {
    ... on Issue { ` + timelinePRsFields + ` } ... on PullRequest { ` + timelinePRsFields + ` } } } }`

const crossRefIssuesQuery = `query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) { issueOrPullRequest(number: $number) {
    ... on Issue { timelineItems(first: 100, after: $after, itemTypes: [CROSS_REFERENCED_EVENT]) {
      pageInfo { hasNextPage endCursor } nodes { ... on CrossReferencedEvent { source { ... on Issue {
        number title url body state repository { nameWithOwner } } } } } } }
    ... on PullRequest { timelineItems(first: 100, after: $after, itemTypes: [CROSS_REFERENCED_EVENT]) {
      pageInfo { hasNextPage endCursor } nodes { ... on CrossReferencedEvent { source { ... on Issue {
        number title url body state repository { nameWithOwner } } } } } } }
  } } }`

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// nullable is a GraphQL cursor: null for the first page.
func nullable(cursor string) any {
	if cursor == "" {
		return nil
	}

	return cursor
}

// BackportIssues are the open backport issues ("[Release-1.37] ...") of repo that reference the issue
// or a pull request that fixed it (a backport's body names one or the other), on any board column.
func (g *gitHub) BackportIssues(ctx context.Context, repo string, issue int) ([]projectIssue, error) {
	prs, prsErr := g.MergedPRs(ctx, repo, issue)
	if prsErr != nil {
		return nil, prsErr
	}

	var merged []int
	for _, pr := range prs {
		merged = append(merged, pr.Number)
	}

	all, err := backportsOf(ctx, g, repo, issue, merged)
	if err != nil {
		return nil, err
	}

	return slices.DeleteFunc(all, func(b projectIssue) bool { return b.State != "OPEN" }), nil
}

// backportsReferencing are the backport issues of repo that reference any of refs.
func (g *gitHub) backportsReferencing(ctx context.Context, repo string, refs []int) ([]projectIssue, error) {
	var backports []projectIssue
	for _, n := range refs {
		sources, sourcesErr := g.referencingIssues(ctx, repo, n)
		if sourcesErr != nil {
			return nil, sourcesErr
		}

		for _, s := range sources {
			seen := slices.ContainsFunc(backports, func(b projectIssue) bool { return b.Number == s.Number })
			if s.Number == 0 || s.Repository.NameWithOwner != repo ||
				BranchOf(s.Title) == "" || seen {
				continue
			}
			backports = append(backports, projectIssue{
				Repo: repo, Number: s.Number, Title: s.Title, URL: s.URL,
				Body: s.Body, State: s.State,
			})
		}
	}

	return backports, nil
}

type refSource struct {
	Number     int    `json:"number"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	Body       string `json:"body"`
	State      string `json:"state"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

// referencingIssues are the issues that reference issue or pull request n, from every timeline page.
func (g *gitHub) referencingIssues(ctx context.Context, repo string, n int) ([]refSource, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var sources []refSource
	for after := ""; ; {
		var out struct {
			Repository struct {
				Item struct {
					TimelineItems struct {
						PageInfo pageInfo `json:"pageInfo"`
						Nodes    []struct {
							Source *refSource `json:"source"`
						} `json:"nodes"`
					} `json:"timelineItems"`
				} `json:"issueOrPullRequest"`
			} `json:"repository"`
		}
		vars := map[string]any{"owner": owner, "name": name, "number": n, "after": nullable(after)}
		if queryErr := g.graphql(ctx, crossRefIssuesQuery, vars, &out); queryErr != nil {
			return nil, fmt.Errorf("issues referencing %s#%d: %w", repo, n, queryErr)
		}

		items := out.Repository.Item.TimelineItems
		for _, node := range items.Nodes {
			if node.Source != nil {
				sources = append(sources, *node.Source)
			}
		}
		if !items.PageInfo.HasNextPage {
			return sources, nil
		}
		after = items.PageInfo.EndCursor
	}
}

// IssueRef reads an issue's title and body, and whether the number is a pull request.
func (g *gitHub) IssueRef(ctx context.Context, repo string, n int) (title, body string, pull bool, err error) {
	var issue struct {
		Title       string    `json:"title"`
		Body        string    `json:"body"`
		PullRequest *struct{} `json:"pull_request"`
	}
	if _, getErr := g.getJSON(ctx, fmt.Sprintf("/repos/%s/issues/%d", repo, n), &issue); getErr != nil {
		return "", "", false, getErr
	}

	return issue.Title, issue.Body, issue.PullRequest != nil, nil
}

// FindComment is the URL of the issue's first comment holding marker, "" when none does.
func (g *gitHub) FindComment(ctx context.Context, repo string, issue int, marker string) (string, error) {
	for page := 1; ; page++ {
		var comments []struct {
			Body    string `json:"body"`
			HTMLURL string `json:"html_url"`
		}
		path := fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100&page=%d", repo, issue, page)
		paged, getErr := g.getJSON(ctx, path, &comments)
		if getErr != nil {
			return "", getErr
		}

		for _, c := range comments {
			if strings.Contains(c.Body, marker) {
				return c.HTMLURL, nil
			}
		}
		if !paged {
			return "", nil
		}
	}
}

// MergedPRs lists the merged pull requests of repo that reference or close the issue, with their base.
func (g *gitHub) MergedPRs(ctx context.Context, repo string, number int) ([]BumpPR, error) {
	nodes, nodesErr := g.issueTimelinePRs(ctx, repo, number)
	if nodesErr != nil {
		return nil, nodesErr
	}

	seen := map[int]bool{}
	var prs []BumpPR
	for _, n := range nodes {
		p := n.Source
		if p == nil {
			p = n.Subject
		}
		if p == nil || !p.Merged || p.MergeCommit == nil || p.Repository.NameWithOwner != repo || seen[p.Number] {
			continue
		}
		seen[p.Number] = true
		prs = append(prs, BumpPR{Number: p.Number, Base: p.BaseRefName, MergeCommit: p.MergeCommit.OID})
	}

	return prs, nil
}

type timelinePR struct {
	Number      int    `json:"number"`
	State       string `json:"state"`
	Merged      bool   `json:"merged"`
	BaseRefName string `json:"baseRefName"`
	MergeCommit *struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

type timelinePRNode struct {
	Source  *timelinePR `json:"source"`
	Subject *timelinePR `json:"subject"`
}

// issueTimelinePRs are the pull requests an issue's or pull request's timeline references or connects,
// from every page.
func (g *gitHub) issueTimelinePRs(ctx context.Context, repo string, number int) ([]timelinePRNode, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var nodes []timelinePRNode
	for after := ""; ; {
		var out struct {
			Repository struct {
				Issue struct {
					TimelineItems struct {
						PageInfo pageInfo         `json:"pageInfo"`
						Nodes    []timelinePRNode `json:"nodes"`
					} `json:"timelineItems"`
				} `json:"issueOrPullRequest"`
			} `json:"repository"`
		}
		vars := map[string]any{"owner": owner, "name": name, "number": number, "after": nullable(after)}
		if queryErr := g.graphql(ctx, issuePRsQuery, vars, &out); queryErr != nil {
			return nil, fmt.Errorf("pull requests of %s#%d: %w", repo, number, queryErr)
		}

		items := out.Repository.Issue.TimelineItems
		nodes = append(nodes, items.Nodes...)
		if !items.PageInfo.HasNextPage {
			return nodes, nil
		}
		after = items.PageInfo.EndCursor
	}
}

// ClosingIssue requires a single local issue when a backport names its parent's pull request.
func (g *gitHub) ClosingIssue(ctx context.Context, repo string, pull int) (int, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var out struct {
		Repository struct {
			PullRequest *struct {
				ClosingIssuesReferences struct {
					PageInfo pageInfo    `json:"pageInfo"`
					Nodes    []refSource `json:"nodes"`
				} `json:"closingIssuesReferences"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	q := `query($owner: String!, $name: String!, $number: Int!) { repository(owner: $owner, name: $name) {
	  pullRequest(number: $number) { closingIssuesReferences(first: 100) {
	    pageInfo { hasNextPage }
	    nodes { number repository { nameWithOwner } }
	  } } } }`
	if queryErr := g.graphql(ctx, q, map[string]any{"owner": owner, "name": name, "number": pull}, &out); queryErr != nil {
		return 0, fmt.Errorf("issues %s#%d closes: %w", repo, pull, queryErr)
	}

	pr := out.Repository.PullRequest
	if pr == nil || len(pr.ClosingIssuesReferences.Nodes) == 0 {
		return 0, nil
	}

	if pr.ClosingIssuesReferences.PageInfo.HasNextPage {
		return 0, errAmbiguousParent
	}

	var local int
	for _, ref := range pr.ClosingIssuesReferences.Nodes {
		if !strings.EqualFold(ref.Repository.NameWithOwner, repo) {
			continue
		}
		if local != 0 && local != ref.Number {
			return 0, errAmbiguousParent
		}
		local = ref.Number
	}
	if local == 0 {
		return 0, errForeignParent
	}

	return local, nil
}

// PRFiles returns a pull request's changed files with their patches.
func (g *gitHub) PRFiles(ctx context.Context, repo string, number int) ([]PRFile, error) {
	var files []struct {
		Filename string `json:"filename"`
		Patch    string `json:"patch"`
	}
	paged, getErr := g.getJSON(ctx, fmt.Sprintf("/repos/%s/pulls/%d/files?per_page=100", repo, number), &files)
	if getErr != nil {
		return nil, getErr
	}
	if paged {
		return nil, fmt.Errorf("%s#%d changes more than 100 files: not a bump", repo, number)
	}

	out := make([]PRFile, 0, len(files))
	for _, f := range files {
		out = append(out, PRFile{Name: f.Filename, Patch: f.Patch})
	}

	return out, nil
}

// TagContains reports whether tag (or a branch) already holds commit.
func (g *gitHub) TagContains(ctx context.Context, repo, tag, commit string) (bool, error) {
	var cmp struct {
		Status string `json:"status"`
	}
	if _, getErr := g.getJSON(ctx, fmt.Sprintf("/repos/%s/compare/%s...%s", repo, commit, tag), &cmp); getErr != nil {
		return false, getErr
	}

	// commit...tag is "ahead" (or "identical") when the tag holds the commit.
	return cmp.Status == "ahead" || cmp.Status == "identical", nil
}

// BranchHead is the branch's latest commit.
func (g *gitHub) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	var b struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if _, getErr := g.getJSON(ctx, fmt.Sprintf("/repos/%s/branches/%s", repo, branch), &b); getErr != nil {
		return "", getErr
	}
	if b.Commit.SHA == "" {
		return "", fmt.Errorf("branch %s of %s has no commit", branch, repo)
	}

	return b.Commit.SHA, nil
}

// FileAt is a file's content at ref (a tag or commit); "" when the file is not there.
func (g *gitHub) FileAt(ctx context.Context, repo, path, ref string) (string, error) {
	segments := strings.Split(path, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	resp, doErr := g.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/contents/%s?ref=%s", repo,
		strings.Join(segments, "/"), url.QueryEscape(ref)), nil)
	if doErr != nil {
		return "", doErr
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotFound:
		return "", nil
	case http.StatusOK:
	default:
		return "", fmt.Errorf("github %s %s at %s: %s", repo, path, ref, resp.Status)
	}

	var file struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if decodeErr := json.NewDecoder(resp.Body).Decode(&file); decodeErr != nil {
		return "", fmt.Errorf("github %s %s at %s: %w", repo, path, ref, decodeErr)
	}
	if file.Encoding != "base64" {
		return "", fmt.Errorf("github %s %s at %s: content not returned (%q, a file over 1 MB?)", repo, path, ref,
			file.Encoding)
	}

	content, base64Err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if base64Err != nil {
		return "", fmt.Errorf("github %s %s at %s: %w", repo, path, ref, base64Err)
	}

	return string(content), nil
}

// BumpedBy is the merged pull request ("rancher/rke2#11949", else the commit) of the newest commit whose
// patch of path adds says yes to, among ref's last 30 commits of that path newer than since; "" if none.
func (g *gitHub) BumpedBy(
	ctx context.Context, repo, ref, path string, adds func(patch string) bool, since []string,
) (string, error) {
	var commits []struct {
		SHA string `json:"sha"`
	}
	listPath := fmt.Sprintf("/repos/%s/commits?sha=%s&path=%s&per_page=30", repo, url.QueryEscape(ref),
		url.QueryEscape(path))
	if _, listErr := g.getJSON(ctx, listPath, &commits); listErr != nil {
		return "", listErr
	}

	by := ""
	for _, c := range commits {
		if slices.Contains(since, c.SHA) {
			break
		}

		var commit struct {
			Files []commitFile `json:"files"`
		}
		if _, getErr := g.getJSON(ctx, "/repos/"+repo+"/commits/"+c.SHA, &commit); getErr != nil {
			return "", getErr
		}
		if slices.ContainsFunc(commit.Files, func(f commitFile) bool { return f.Filename == path && adds(f.Patch) }) {
			by = c.SHA
			break
		}
	}
	if by == "" {
		return "", nil
	}

	return g.mergedPullOf(ctx, repo, by)
}

// commitFile is a file a commit changes, with its patch.
type commitFile struct {
	Filename string `json:"filename"`
	Patch    string `json:"patch"`
}

// mergedPullOf is the merged pull request that holds commit, or the commit when none does.
func (g *gitHub) mergedPullOf(ctx context.Context, repo, commit string) (string, error) {
	pr, pullErr := g.mergedPull(ctx, repo, commit)
	if pullErr != nil {
		return "", pullErr
	}
	if pr == 0 {
		return repo + "@" + commit[:min(12, len(commit))], nil
	}

	return fmt.Sprintf("%s#%d", repo, pr), nil
}

// getJSON decodes a GET; paged reports a next page (the caller decides whether that is an error).
func (g *gitHub) getJSON(ctx context.Context, path string, out any) (paged bool, err error) {
	resp, doErr := g.do(ctx, http.MethodGet, path, nil)
	if doErr != nil {
		return false, doErr
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		if resp.StatusCode == http.StatusNotFound {
			return false, fmt.Errorf("github %s: %w: %s", path, errGitHubNotFound, bytes.TrimSpace(msg))
		}

		return false, fmt.Errorf("github %s: %s: %s", path, resp.Status, bytes.TrimSpace(msg))
	}
	if decodeErr := json.NewDecoder(resp.Body).Decode(out); decodeErr != nil {
		return false, fmt.Errorf("github %s: %w", path, decodeErr)
	}

	return strings.Contains(resp.Header.Get("Link"), `rel="next"`), nil
}

// errGitHubNotFound: a GET answered 404, the same text as its status line.
var errGitHubNotFound = errors.New("404 Not Found")

// errGraphQLNotFound: the query names an object GitHub does not have (a wrong number, for example).
var errGraphQLNotFound = errors.New("github graphql: not found")

func (g *gitHub) graphql(ctx context.Context, query string, vars map[string]any, out any) error {
	body, marshalErr := json.Marshal(map[string]any{"query": query, "variables": vars})
	if marshalErr != nil {
		return marshalErr
	}

	resp, doErr := g.do(ctx, http.MethodPost, "/graphql", bytes.NewReader(body))
	if doErr != nil {
		return doErr
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("github graphql: %s: %s", resp.Status, bytes.TrimSpace(msg))
	}

	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if decodeErr := json.NewDecoder(resp.Body).Decode(&envelope); decodeErr != nil {
		return fmt.Errorf("github graphql: %w", decodeErr)
	}
	if len(envelope.Errors) > 0 {
		if envelope.Errors[0].Type == "NOT_FOUND" {
			return fmt.Errorf("%w: %s", errGraphQLNotFound, envelope.Errors[0].Message)
		}

		return errors.New("github graphql: " + envelope.Errors[0].Message)
	}

	return json.Unmarshal(envelope.Data, out)
}
