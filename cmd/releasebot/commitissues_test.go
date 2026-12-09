package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

// An RC that failed does not cost the others their report: the MD is written with both, then the error.
func TestReportCommitsKeepsAPartialReport(t *testing.T) {
	dir := t.TempDir()
	reports := []releasebot.CommitReport{
		{Product: "k3s", RC: "v1.36.7-rc1+k3s1", Err: "github: 403 Forbidden"},
		{Product: "k3s", RC: "v1.37.3-rc1+k3s1", GA: "v1.37.2+k3s1", Milestone: "2026-11 Release Cycle"},
	}

	err := reportCommits(reports, errors.New("commit check of v1.36.7-rc1+k3s1: 403"), dir)
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err %v", err)
	}

	files, _ := filepath.Glob(filepath.Join(dir, "*.md"))
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	raw, _ := os.ReadFile(files[0])
	if !strings.Contains(string(raw), "The check failed: github: 403 Forbidden") ||
		!strings.Contains(string(raw), "## v1.37.3-rc1+k3s1 (since v1.37.2+k3s1)") {
		t.Fatalf("md:\n%s", raw)
	}
}

// rb commits names a month as 2026-12, 12, dec or december (of -month's year); empty is -month.
func TestCycleMonth(t *testing.T) {
	for arg, want := range map[string]string{
		"": "2026-12", "2026-11": "2026-11", "11": "2026-11", "03": "2026-03", "Nov": "2026-11", "december": "2026-12",
	} {
		if got, err := cycleMonth(arg, "2026-12"); err != nil || got != want {
			t.Errorf("cycleMonth(%q) = %q, %v; want %q", arg, got, err, want)
		}
	}

	for _, bad := range []string{"13", "v1.37.3-rc1", "2026-13", "decemberx"} {
		if _, err := cycleMonth(bad, "2026-12"); err == nil {
			t.Errorf("cycleMonth(%q): no error", bad)
		}
	}
}
