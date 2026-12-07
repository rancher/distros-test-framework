package releasebot

import (
	"fmt"
	"strings"
)

// RenderCommitReports is the captain's MD: per RC, the changes that need QA's attention, the release
// cycle's open issues not in To Test, then the rest folded.
func RenderCommitReports(reports []CommitReport) string {
	var b strings.Builder
	b.WriteString("# Commit check (Qase K3SRKE2-177)\n\n")
	for i := range reports {
		writeCommitReport(&b, &reports[i])
	}

	return b.String()
}

// CommitSummary is one line per RC for the terminal.
func CommitSummary(r *CommitReport) string {
	if r.Err != "" {
		return fmt.Sprintf("%s: the check failed: %s", r.RC, r.Err)
	}

	gaps, ok, ci := splitChanges(r.Changes)
	pending := 0
	for _, i := range r.OpenIssues {
		if i.Status != "To Test" {
			pending++
		}
	}

	return fmt.Sprintf("%s since %s: %d changes, %d need attention, %d validated, %d CI/test only; "+
		"%s: %d open not in To Test", r.RC, r.GA, len(r.Changes), len(gaps), len(ok), len(ci), orNone(r.Milestone), pending)
}

func splitChanges(changes []Change) (gaps, ok, ci []Change) {
	for _, c := range changes {
		switch {
		case c.CIOnly:
			ci = append(ci, c)
		case len(c.Gaps()) > 0:
			gaps = append(gaps, c)
		default:
			ok = append(ok, c)
		}
	}

	return gaps, ok, ci
}

func writeCommitReport(b *strings.Builder, r *CommitReport) {
	if r.Err != "" {
		fmt.Fprintf(b, "## %s\n\nThe check failed: %s\n\n", r.RC, r.Err)
		return
	}

	repo := productRepo[r.Product]
	gaps, ok, ci := splitChanges(r.Changes)

	fmt.Fprintf(b, "## %s (since %s)\n\n", r.RC, r.GA)
	fmt.Fprintf(b, "[%d changes](%s): %d need attention, %d with validated issues, %d CI/test only.\n\n",
		len(r.Changes), compareURL(repo, r.GA, r.RC), len(gaps), len(ok), len(ci))
	if len(gaps) > 0 {
		b.WriteString("**Need an issue in To Test or Done**\n\n")
		for _, c := range gaps {
			fmt.Fprintf(b, "- %s %s: %s\n", changeLink(repo, &c), c.Title, gapLinks(repo, &c))
		}
		b.WriteString("\n")
	}

	writeOpenIssues(b, repo, r)
	writeFolded(b, "With validated issues", repo, ok)
	writeFolded(b, "CI/test only", repo, ci)
}

func writeOpenIssues(b *strings.Builder, repo string, r *CommitReport) {
	if r.Milestone == "" {
		b.WriteString("No release cycle milestone found for this version.\n\n")
		return
	}

	fmt.Fprintf(b, "**%s: open issues not in To Test**\n\n", r.Milestone)
	listed := 0
	for _, i := range r.OpenIssues {
		if i.Status == "To Test" {
			continue
		}
		fmt.Fprintf(b, "- %s %s: %s\n", issueLink(repo, i), i.Title, i.Status)
		listed++
	}
	if listed == 0 {
		b.WriteString("- none\n")
	}
	b.WriteString("\n")
}

func writeFolded(b *strings.Builder, summary, repo string, changes []Change) {
	if len(changes) == 0 {
		return
	}

	fmt.Fprintf(b, "<details><summary>%s (%d)</summary>\n\n", summary, len(changes))
	for _, c := range changes {
		var issues []string
		for _, i := range c.Issues {
			issues = append(issues, fmt.Sprintf("%s %s", issueLink(repo, i), i.Status))
		}
		fmt.Fprintf(b, "- %s %s %s\n", changeLink(repo, &c), c.Title, strings.Join(issues, ", "))
	}
	b.WriteString("\n</details>\n\n")
}

// gapLinks names what is missing: no PR, no issue, each linked issue not yet validated, and each PR a
// bundle carries that links no issue.
func gapLinks(repo string, c *Change) string {
	if c.Number == 0 || (len(c.Issues) == 0 && len(c.Uncovered) == 0) {
		return strings.Join(c.Gaps(), ", ")
	}

	var gaps []string
	for _, i := range c.Issues {
		if !i.Validated() {
			gaps = append(gaps, fmt.Sprintf("%s %s", issueLink(repo, i), i.Status))
		}
	}
	for _, pr := range c.Uncovered {
		gaps = append(gaps, fmt.Sprintf("[#%d](https://github.com/%s/pull/%d) has no issue", pr, repo, pr))
	}

	return strings.Join(gaps, ", ")
}

func changeLink(repo string, c *Change) string {
	if c.Number == 0 {
		return fmt.Sprintf("[%s](https://github.com/%s/commit/%s)", c.Commit, repo, c.Commit)
	}

	return fmt.Sprintf("[#%d](https://github.com/%s/pull/%d)", c.Number, repo, c.Number)
}

// issueLink names an issue of another repository with its repository.
func issueLink(repo string, i IssueState) string {
	if i.Repo == "" || i.Repo == repo {
		return fmt.Sprintf("[#%d](https://github.com/%s/issues/%d)", i.Number, repo, i.Number)
	}

	return fmt.Sprintf("[%s#%d](https://github.com/%s/issues/%d)", i.Repo, i.Number, i.Repo, i.Number)
}

func orNone(s string) string {
	if s == "" {
		return "no release cycle milestone"
	}

	return s
}
