package testcase

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/onsi/ginkgo/v2/types"

	"github.com/rancher/distros-test-framework/internal/pkg/qase"
)

// EvidenceSection is a heading of the KDM issue comment and the specs whose screenshots go under it.
// Shot, when set, keeps only the screenshots it accepts, e.g. one of a spec's several.
type EvidenceSection struct {
	Title string
	Specs []string
	Shot  func(path string) bool
}

func (sec EvidenceSection) keeps(path string) bool { return sec.Shot == nil || sec.Shot(path) }

// WriteEvidence writes kdm-evidence.md. When every spec that ran passed, it starts with a comment to paste
// into the KDM issue, with the screenshot file to drag in under each check; otherwise it says not to post.
// Both end with a table of every screenshot and the spec it belongs to.
func (r *RancherDay1) WriteEvidence(specs []types.SpecReport, heading string, sections []EvidenceSection) (string, error) {
	return r.writeEvidence("kdm-evidence.md", specs, heading, sections, false)
}

// WriteShortEvidence writes kdm-evidence-short.md: the same pass/fail gate and header, but only the
// sections' screenshots (e.g. the dropdowns and the final cluster list), without the list of every check.
func (r *RancherDay1) WriteShortEvidence(
	specs []types.SpecReport, heading string, sections []EvidenceSection,
) (string, error) {
	return r.writeEvidence("kdm-evidence-short.md", specs, heading, sections, true)
}

func (r *RancherDay1) writeEvidence(
	file string, specs []types.SpecReport, heading string, sections []EvidenceSection, short bool,
) (string, error) {
	if err := os.MkdirAll(r.artifactsDir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", r.artifactsDir, err)
	}
	rel := func(p string) string {
		if out, err := filepath.Rel(r.artifactsDir, p); err == nil {
			return out
		}
		return p
	}
	path := filepath.Join(r.artifactsDir, file)

	return path, os.WriteFile(path, []byte(r.evidence(specs, heading, sections, rel, short)), 0o600)
}

func (r *RancherDay1) evidence(
	specs []types.SpecReport, heading string, sections []EvidenceSection, rel func(string) string, short bool,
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
		r.kdmComment(&b, passed, heading, sections, rel, short)
		line("\n---")
	}

	title := "All screenshots"
	if short {
		title = "Screenshots"
	}
	line("\n## %s\n", title)
	line("| Screenshot | Check | Result |")
	line("|---|---|---|")
	for i := range specs {
		for _, p := range qase.Screenshots(&specs[i]) {
			if !short || inSections(sections, specs[i].LeafNodeText, p) {
				line("| %#q | %s | %s |", rel(p), specs[i].LeafNodeText, specs[i].State)
			}
		}
	}

	return b.String()
}

// inSections reports whether a section lists spec and keeps its screenshot path.
func inSections(sections []EvidenceSection, spec, path string) bool {
	for _, sec := range sections {
		if slices.Contains(sec.Specs, spec) && sec.keeps(path) {
			return true
		}
	}

	return false
}

func (r *RancherDay1) kdmComment(b *strings.Builder, passed []*types.SpecReport, heading string,
	sections []EvidenceSection, rel func(string) string, short bool,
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

	byName := map[string]*types.SpecReport{}
	if !short {
		line("\n### Tests performed\n")
	}
	for _, s := range passed {
		if !short {
			line("- %s", s.LeafNodeText)
		}
		byName[s.LeafNodeText] = s
	}

	writeSections(line, sections, byName, rel)
}

// writeSections lists, under each section's title, the passed specs' kept screenshots.
func writeSections(line func(string, ...any), sections []EvidenceSection, byName map[string]*types.SpecReport,
	rel func(string) string,
) {
	for _, sec := range sections {
		var shots []string
		for _, name := range sec.Specs {
			s, ok := byName[name]
			if !ok {
				continue
			}
			var files []string
			for _, f := range qase.Screenshots(s) {
				if sec.keeps(f) {
					files = append(files, fmt.Sprintf("%#q", rel(f)))
				}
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
