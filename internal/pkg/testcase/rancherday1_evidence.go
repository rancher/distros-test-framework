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

// WriteEvidence writes kdm-evidence.md: the screenshots of kdmSpecs in that order, then the last
// screenshot of finalSpecs as the final cluster list, then every screenshot with the spec it proves.
func (r *RancherDay1) WriteEvidence(specs []types.SpecReport, kdmSpecs, finalSpecs []string) (string, error) {
	path := filepath.Join(r.artifactsDir, "kdm-evidence.md")
	if err := os.MkdirAll(r.artifactsDir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", r.artifactsDir, err)
	}
	rel := func(p string) string {
		if out, err := filepath.Rel(r.artifactsDir, p); err == nil {
			return out
		}
		return p
	}

	return path, os.WriteFile(path, []byte(evidenceIndex(specs, kdmSpecs, finalSpecs, rel)), 0o600)
}

func evidenceIndex(specs []types.SpecReport, kdmSpecs, finalSpecs []string, rel func(string) string) string {
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	byName := map[string]*types.SpecReport{}
	for i := range specs {
		byName[specs[i].LeafNodeText] = &specs[i]
	}
	shot := func(r *types.SpecReport, p string) string {
		return fmt.Sprintf("%#q: %s (%s)", rel(p), r.LeafNodeText, r.State)
	}

	line("# KDM evidence\n")
	line("Screenshots in the order a KDM issue comment uses; paths are relative to this file.\n")
	n := 0
	for _, name := range kdmSpecs {
		r, ok := byName[name]
		if !ok {
			continue
		}
		for _, p := range qase.Screenshots(r) {
			n++
			line("%d. %s", n, shot(r, p))
		}
	}
	var final *types.SpecReport
	var finalShot string
	for i := range specs {
		if !slices.Contains(finalSpecs, specs[i].LeafNodeText) {
			continue
		}
		for _, p := range qase.Screenshots(&specs[i]) {
			final, finalShot = &specs[i], p
		}
	}
	if final != nil {
		line("%d. Final cluster list: %s", n+1, shot(final, finalShot))
	} else if n == 0 {
		line("No KDM screenshots were taken.")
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
