package releasebot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
)

// Posting a bump MD, only when the captain runs -bumps-post after reading it: each section on its
// main issue, a link to that comment on each backport, and (with -bumps-close) the issues closed.

// Comment posts body on an issue and returns the comment's URL.
func (g *gitHub) Comment(ctx context.Context, repo string, issue int, body string) (string, error) {
	raw, marshalErr := json.Marshal(map[string]string{"body": body})
	if marshalErr != nil {
		return "", marshalErr
	}

	resp, doErr := g.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", repo, issue), bytes.NewReader(raw))
	if doErr != nil {
		return "", doErr
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return "", fmt.Errorf("comment on %s#%d: %s: %s", repo, issue, resp.Status, bytes.TrimSpace(msg))
	}
	var c struct {
		HTMLURL string `json:"html_url"`
	}
	if decodeErr := json.NewDecoder(resp.Body).Decode(&c); decodeErr != nil {
		return "", fmt.Errorf("comment on %s#%d: %w", repo, issue, decodeErr)
	}

	return c.HTMLURL, nil
}

// CloseIssue closes an issue as completed.
func (g *gitHub) CloseIssue(ctx context.Context, repo string, issue int) error {
	raw := []byte(`{"state":"closed","state_reason":"completed"}`)
	resp, doErr := g.do(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/issues/%d", repo, issue), bytes.NewReader(raw))
	if doErr != nil {
		return doErr
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("close %s#%d: %s: %s", repo, issue, resp.Status, bytes.TrimSpace(msg))
	}

	return nil
}

// OpenBackports are the numbers of the open backports of the issue (BackportIssues).
func (g *gitHub) OpenBackports(ctx context.Context, repo string, issue int) ([]int, error) {
	backports, backportsErr := g.BackportIssues(ctx, repo, issue)
	if backportsErr != nil {
		return nil, backportsErr
	}

	numbers := make([]int, 0, len(backports))
	for _, b := range backports {
		numbers = append(numbers, b.Number)
	}

	return numbers, nil
}

// bumpPoster is what posting needs from GitHub (gitHub; a fake in tests).
type bumpPoster interface {
	parentSource
	ToTestIssues(ctx context.Context, org string, number int) ([]projectIssue, error)
	Comment(ctx context.Context, repo string, issue int, body string) (string, error)
	CloseIssue(ctx context.Context, repo string, issue int) error
	OpenBackports(ctx context.Context, repo string, issue int) ([]int, error)
	FindComment(ctx context.Context, repo string, issue int, marker string) (string, error)
}

// Only post the report the captain confirmed. The ledger lets a retry continue after a partial post.
func postBumpMD(ctx context.Context, gh bumpPoster, file string, approved []byte, closeIssues bool, log logFunc) error {
	raw, readErr := os.ReadFile(file)
	if readErr != nil {
		return readErr
	}
	if !bytes.Equal(raw, approved) {
		return fmt.Errorf("%s changed during confirmation. Review it again. Nothing posted", file)
	}

	sections, parseErr := ParseBumpMD(string(raw))
	if parseErr != nil {
		return parseErr
	}
	if len(sections) == 0 {
		return fmt.Errorf("%s has no bump section to post", file)
	}

	release, lockErr := AcquireInstanceLock(file + ".lock")
	if lockErr != nil {
		return fmt.Errorf("post %s: %w", file, lockErr)
	}
	defer release()

	ledger := file + ".posted.json"
	done := map[string]string{}
	if prev, prevErr := os.ReadFile(ledger); prevErr == nil {
		if decodeErr := json.Unmarshal(prev, &done); decodeErr != nil {
			return fmt.Errorf("read %s: %w", ledger, decodeErr)
		}
	}
	if issuesErr := checkSectionIssues(ctx, gh, sections, done); issuesErr != nil {
		return issuesErr
	}
	if closeIssues {
		if accessErr := checkBoardAccess(ctx, gh, sections); accessErr != nil {
			return accessErr
		}
	}

	record := func(key, value string) error {
		done[key] = value
		out, _ := json.MarshalIndent(done, "", " ")

		return writeDurable(ledger, out)
	}

	for i := range sections {
		if postErr := postBumpSection(ctx, gh, &sections[i], closeIssues, done, record, log); postErr != nil {
			return postErr
		}
	}

	return nil
}

// postBumpSection posts s on its main issue, links it on each backport and, when asked, closes them;
// done and record are the ledger of what was already done.
func postBumpSection(
	ctx context.Context, gh bumpPoster, s *BumpSection, closeIssues bool, done map[string]string,
	record func(key, value string) error, log logFunc,
) error {
	// Keyed by the body: new results for the issue are a new comment. The marker finds a comment whose
	// reply was lost, so a rerun does not post it twice.
	sum := sha256.Sum256([]byte(s.Body))
	mainKey := fmt.Sprintf("comment %s#%d %x", s.Repo, s.Issue, sum)
	marker := fmt.Sprintf("<!-- releasebot bump %x -->", sum[:6])
	url := done[mainKey]
	if url == "" {
		posted, postErr := commentOnce(ctx, gh, s.Repo, s.Issue, s.Body+"\n"+marker+"\n", marker)
		if postErr != nil {
			return postErr
		}
		url = posted
		if recordErr := record(mainKey, url); recordErr != nil {
			return recordErr
		}
	}
	log("info", "%s#%d: %s", s.Repo, s.Issue, url)

	for _, bp := range s.Backports {
		link := "Validated here: " + url
		if postErr := once(done, backportStep("link", s, bp), record, func() error {
			_, linkErr := commentOnce(ctx, gh, s.Repo, bp, link, link)
			return linkErr
		}); postErr != nil {
			return postErr
		}
	}

	if !closeIssues {
		return nil
	}

	return closeBumpSection(ctx, gh, s, done, record, log)
}

// closeBumpSection closes the section's validated backports, then its main issue once none of the
// main issue's backports is open.
func closeBumpSection(
	ctx context.Context, gh bumpPoster, s *BumpSection, done map[string]string, record func(key, value string) error,
	log logFunc,
) error {
	for _, n := range s.Backports {
		if closeErr := once(done, backportStep("close", s, n), record, func() error {
			return gh.CloseIssue(ctx, s.Repo, n)
		}); closeErr != nil {
			return closeErr
		}
	}

	// The main issue closes once no backport of it is open: those of the section not validated, any
	// GitHub links to it (a reopened one too) and those a fresh plan would add by title.
	open, openErr := gh.OpenBackports(ctx, s.Repo, s.Issue)
	if openErr != nil {
		return openErr
	}
	byTitle, titleErr := titleBackports(ctx, gh, s)
	if titleErr != nil {
		return titleErr
	}
	for _, n := range append(open, byTitle...) {
		if !slices.Contains(s.Open, n) {
			s.Open = append(s.Open, n)
		}
	}
	if len(s.Open) > 0 {
		log("info", "%s#%d stays open (backports %v still open); its %d validated backports closed",
			s.Repo, s.Issue, s.Open, len(s.Backports))
		return nil
	}

	if closeErr := once(done, fmt.Sprintf("close %s#%d", s.Repo, s.Issue), record, func() error {
		return gh.CloseIssue(ctx, s.Repo, s.Issue)
	}); closeErr != nil {
		return closeErr
	}
	log("info", "%s#%d and its %d backports closed", s.Repo, s.Issue, len(s.Backports))

	return nil
}

// titleBackports are the open To Test backports with the main issue's title and no other parent. GitHub
// does not link them, but a fresh plan groups them under it (GroupBumps).
func titleBackports(ctx context.Context, gh bumpPoster, s *BumpSection) ([]int, error) {
	board, boardErr := bumpBoard(ctx, gh, s.Repo)
	if boardErr != nil {
		return nil, boardErr
	}
	// From GitHub: the main issue may have left To Test since the plan.
	mainTitle, _, _, refErr := gh.IssueRef(ctx, s.Repo, s.Issue)
	if refErr != nil {
		return nil, fmt.Errorf("title of %s#%d: %w", s.Repo, s.Issue, refErr)
	}

	var open []int
	for _, pi := range board {
		if BranchOf(pi.Title) == "" || pi.State != "OPEN" || sameBump(pi.Title) != sameBump(mainTitle) {
			continue
		}

		parent, parentErr := backportParent(ctx, gh, s.Repo, pi.Number, pi.Body)
		if parentErr != nil {
			return nil, parentErr
		}
		if parent == 0 || parent == s.Issue {
			open = append(open, pi.Number)
		}
	}

	return open, nil
}

// checkBoardAccess reads each section's To Test board before the first write: closing needs it.
func checkBoardAccess(ctx context.Context, gh bumpPoster, sections []BumpSection) error {
	for _, s := range sections {
		if _, boardErr := bumpBoard(ctx, gh, s.Repo); boardErr != nil {
			return fmt.Errorf("closing %s#%d reads the To Test board: %w. Nothing posted", s.Repo, s.Issue, boardErr)
		}
	}

	return nil
}

// backportStep is a ledger key bound to the section's main issue: a report that moves the backport
// to another main issue repeats the step and its checks.
func backportStep(step string, s *BumpSection, n int) string {
	return fmt.Sprintf("%s %s#%d for #%d", step, s.Repo, n, s.Issue)
}

// commentOnce posts body unless the issue already has a comment holding marker (a post whose reply was
// lost), and returns the comment's URL.
func commentOnce(ctx context.Context, gh bumpPoster, repo string, issue int, body, marker string) (string, error) {
	url, findErr := gh.FindComment(ctx, repo, issue, marker)
	if findErr != nil {
		return "", fmt.Errorf("comments of %s#%d: %w", repo, issue, findErr)
	}
	if url != "" {
		return url, nil
	}

	return gh.Comment(ctx, repo, issue, body)
}

// Recheck every target before the first write. A saved report may name an outdated parent. A backport
// this section already closed may have left the lists the fallback reads, but its body must still agree.
func checkSectionIssues(ctx context.Context, gh bumpPoster, sections []BumpSection, done map[string]string) error {
	for _, s := range sections {
		for _, n := range append([]int{s.Issue}, s.Backports...) {
			title, body, pull, refErr := gh.IssueRef(ctx, s.Repo, n)
			if refErr != nil {
				return fmt.Errorf("check %s#%d: %w", s.Repo, n, refErr)
			}
			if pull {
				return fmt.Errorf("%s#%d is a pull request, not an issue: nothing posted", s.Repo, n)
			}
			if n == s.Issue {
				continue
			}

			parent, parentErr := resolveParent(ctx, gh, s.Repo, body)
			if parentErr == nil && parent == 0 && done[backportStep("close", &s, n)] != "" {
				continue
			}
			if parentErr == nil && parent == 0 {
				parent, parentErr = fallbackParent(ctx, gh, s.Repo, n, title)
			}
			if parentErr != nil {
				return fmt.Errorf("check parent of %s#%d: %w", s.Repo, n, parentErr)
			}

			switch {
			case parent == 0:
				return fmt.Errorf("%s#%d has no unique main issue, report names #%d. Nothing posted", s.Repo, n, s.Issue)
			case parent != s.Issue:
				return fmt.Errorf("%s#%d belongs to #%d, report names #%d. Nothing posted", s.Repo, n, parent, s.Issue)
			}
		}
	}

	return nil
}

// fallbackParent applies the plan's rules to a backport whose body leads nowhere: the only To Test main
// issue with its title (GroupBumps) or, off the board, the only one GitHub lists it under (offBoardBackports).
func fallbackParent(ctx context.Context, gh bumpPoster, repo string, n int, title string) (int, error) {
	board, boardErr := bumpBoard(ctx, gh, repo)
	if boardErr != nil {
		return 0, boardErr
	}
	onBoard := slices.ContainsFunc(board, func(pi projectIssue) bool { return pi.Number == n })

	var owners []int
	for _, pi := range board {
		if BranchOf(pi.Title) != "" || !IsBumpTitle(pi.Title) {
			continue
		}
		if onBoard {
			if sameBump(pi.Title) == sameBump(title) {
				owners = append(owners, pi.Number)
			}
			continue
		}

		open, openErr := gh.OpenBackports(ctx, repo, pi.Number)
		if openErr != nil {
			return 0, fmt.Errorf("backports of %s#%d: %w", repo, pi.Number, openErr)
		}
		if slices.Contains(open, n) {
			owners = append(owners, pi.Number)
		}
	}

	if len(owners) != 1 {
		return 0, nil
	}

	return owners[0], nil
}

// bumpBoard is the To Test column planning reads for repo, its own issues only.
func bumpBoard(ctx context.Context, gh bumpPoster, repo string) ([]projectIssue, error) {
	var board []projectIssue
	for _, p := range bumpProjects {
		if productRepo[p.product] != repo {
			continue
		}

		issues, listErr := gh.ToTestIssues(ctx, p.org, p.number)
		if listErr != nil {
			return nil, fmt.Errorf("to test issues of %s project %d: %w", p.org, p.number, listErr)
		}
		for _, pi := range issues {
			if pi.Repo == repo {
				board = append(board, pi)
			}
		}
	}

	return board, nil
}

// once runs step unless the ledger already has key, and records it when it succeeds.
func once(done map[string]string, key string, record func(string, string) error, step func() error) error {
	if done[key] != "" {
		return nil
	}
	if stepErr := step(); stepErr != nil {
		return stepErr
	}

	return record(key, "done")
}

// PostBumpMD posts with the app's GitHub token (it needs to comment on and close the issues).
func (a *App) PostBumpMD(ctx context.Context, file string, approved []byte, closeIssues bool) error {
	return postBumpMD(ctx, a.cfg.NewGitHub(a.cfg.GitHubToken), file, approved, closeIssues, a.cfg.Log)
}
