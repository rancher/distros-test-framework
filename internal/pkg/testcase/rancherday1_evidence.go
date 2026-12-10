package testcase

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/onsi/ginkgo/v2/types"

	"github.com/rancher/distros-test-framework/internal/pkg/qase"
)

// EvidenceSection is a heading of the KDM issue comment and the specs whose screenshots go under it.
type EvidenceSection struct {
	Title string
	Specs []string
}

// WriteEvidence writes kdm-evidence.md. When every spec that ran passed, it starts with a comment to paste
// into the KDM issue, with the screenshot file to drag in under each check; otherwise it says not to post.
// Both end with a table of every screenshot and the spec it belongs to.
func (r *RancherDay1) WriteEvidence(specs []types.SpecReport, heading string, sections []EvidenceSection) (string, error) {
	if err := os.MkdirAll(r.artifactsDir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", r.artifactsDir, err)
	}
	rel := func(p string) string {
		if out, err := filepath.Rel(r.artifactsDir, p); err == nil {
			return out
		}
		return p
	}
	path := filepath.Join(r.artifactsDir, "kdm-evidence.md")

	return path, os.WriteFile(path, []byte(r.evidence(specs, heading, sections, rel)), 0o600)
}

func (r *RancherDay1) evidence(
	specs []types.SpecReport, heading string, sections []EvidenceSection, rel func(string) string,
) string {
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	line("# KDM evidence\n")
	if notPassed := failedSpecs(specs); len(notPassed) > 0 {
		line("**Do not post this run to the KDM issue.** These did not pass:\n")
		for _, s := range notPassed {
			line("- %s (%s)", s.FullText(), s.State)
		}
	} else if passed := passedSpecs(specs); len(passed) == 0 {
		line("**Do not post this run to the KDM issue:** no spec passed.")
	} else {
		line("Every spec that ran passed. Paste the text between the lines into the KDM issue, and drag each " +
			"listed file from `screenshots/` in where it is named.\n\n---\n")
		r.kdmComment(&b, passed, heading, sections, rel)
		line("\n---")
	}

	line("\n## All screenshots\n")
	line("| Screenshot | Check | Result |")
	line("|---|---|---|")
	for i := range specs {
		for _, p := range qase.Screenshots(&specs[i]) {
			line("| %#q | %s | %s |", rel(p), specs[i].LeafNodeText, specs[i].State)
		}
	}

	return b.String()
}

func (r *RancherDay1) kdmComment(
	b *strings.Builder, passed []*types.SpecReport, heading string, sections []EvidenceSection, rel func(string) string,
) {
	line := func(format string, a ...any) { fmt.Fprintf(b, format+"\n", a...) }
	versions := make([]string, len(r.Targets))
	for i, t := range r.Targets {
		versions[i] = t.Version
	}
	line("# %s", heading)
	line("## Rancher %s on %s\n", orUnknown(r.rancherVersion), strings.Join(versions, ", "))
	line("### KDM\n%s", r.DataURL)
	if r.KDMBranch != "" {
		line("\nKDM PR %s, base branch `%s`.", r.KDMSource, r.KDMBranch)
	}

	line("\n### Versions tested\n")
	line("- Rancher %s on a %s %s host cluster", orUnknown(r.rancherVersion), r.Product, r.Version)
	for _, t := range r.Targets {
		if r.RunImport && t.PreviousVersion != "" {
			line("- %s (imported cluster upgraded from %s)", t.Version, t.PreviousVersion)
		} else {
			line("- %s", t.Version)
		}
	}

	line("\n### Tests performed\n")
	byName := map[string]*types.SpecReport{}
	for _, s := range passed {
		line("- %s", s.LeafNodeText)
		byName[s.LeafNodeText] = s
	}

	for _, sec := range sections {
		var shots []string
		for _, name := range sec.Specs {
			s, ok := byName[name]
			if !ok {
				continue
			}
			files := qase.Screenshots(s)
			for i := range files {
				files[i] = fmt.Sprintf("%#q", rel(files[i]))
			}
			if len(files) > 0 {
				shots = append(shots, fmt.Sprintf("- %s: %s", name, strings.Join(files, ", ")))
			}
		}
		if len(shots) > 0 {
			line("\n### %s\n\n%s", sec.Title, strings.Join(shots, "\n"))
		}
	}
}

// failedSpecs returns the specs that ended in a failure state; a cleanup failure doesn't void the evidence.
func failedSpecs(specs []types.SpecReport) []*types.SpecReport {
	var out []*types.SpecReport
	for i := range specs {
		if specs[i].LeafNodeType == types.NodeTypeIt && specs[i].State.Is(types.SpecStateFailureStates) {
			out = append(out, &specs[i])
		}
	}

	return out
}

func passedSpecs(specs []types.SpecReport) []*types.SpecReport {
	var out []*types.SpecReport
	for i := range specs {
		if specs[i].LeafNodeType == types.NodeTypeIt && specs[i].State == types.SpecStatePassed {
			out = append(out, &specs[i])
		}
	}

	return out
}

func orUnknown(v string) string {
	if v == "" {
		return "(version not read)"
	}
	return v
}
