package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

// runCommitIssues runs the Qase K3SRKE2-177 check for the RC tags of -message: it prints each RC's gaps
// and writes the MD under ~/releasebot/commit-issues. Without RC tags it lists the release cycle of the
// month -message names (-month when empty) instead. It reads GitHub only.
func runCommitIssues(o *options) error {
	if o.messageFile != "" {
		raw, readErr := os.ReadFile(o.messageFile)
		if readErr != nil {
			return readErr
		}
		o.message = string(raw)
	}

	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		return homeErr
	}
	dir := filepath.Join(home, "releasebot", "commit-issues")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	req := releasebot.ParseRequest(o.message)
	if len(req.K3s)+len(req.RKE2) == 0 {
		month, monthErr := cycleMonth(o.message, o.month)
		if monthErr != nil {
			return monthErr
		}

		reports, checkErr := newApp(o).CheckCycles(ctx, month)

		return reportCycles(reports, checkErr, month, dir)
	}

	reports, checkErr := newApp(o).CheckCommits(ctx, req)
	if len(reports) == 0 {
		return checkErr
	}

	return reportCommits(reports, checkErr, dir)
}

// cycleMonth is the YYYY-MM month arg names: 2026-12, or 12, dec or december of current's year (YYYY-MM);
// an empty arg is current.
func cycleMonth(arg, current string) (string, error) {
	now, currentErr := time.Parse("2006-01", current)
	if currentErr != nil {
		return "", fmt.Errorf("-month %q: %w", current, currentErr)
	}

	arg = strings.TrimSpace(arg)
	if arg == "" {
		return now.Format("2006-01"), nil
	}
	if t, parseErr := time.Parse("2006-01", arg); parseErr == nil {
		return t.Format("2006-01"), nil
	}
	for _, layout := range []string{"1", "Jan", "January"} {
		if t, parseErr := time.Parse(layout, arg); parseErr == nil {
			return fmt.Sprintf("%d-%02d", now.Year(), t.Month()), nil
		}
	}

	return "", fmt.Errorf("%q is neither a month (2026-12, 12, dec) nor RC tags (v1.37.3-rc1+k3s1)", arg)
}

// reportCycles writes the MD and prints the release cycles, also when one repository failed.
func reportCycles(reports []releasebot.CycleReport, checkErr error, month, dir string) error {
	md := "# Release cycle " + month + "\n\n" + releasebot.RenderCycleReports(reports, true)
	path, writeErr := writeCommitMD(dir, md)
	if writeErr != nil {
		return errors.Join(checkErr, writeErr)
	}

	fmt.Printf("%sreport: %s\n", releasebot.RenderCycleReports(reports, false), path)

	return checkErr
}

// reportCommits writes the MD and prints every RC, also when some RCs failed; their error comes last.
func reportCommits(reports []releasebot.CommitReport, checkErr error, dir string) error {
	path, writeErr := writeCommitMD(dir, releasebot.RenderCommitReports(reports))
	if writeErr != nil {
		return errors.Join(checkErr, writeErr)
	}

	for i := range reports {
		fmt.Printf("%s\n\n", releasebot.CommitSummary(&reports[i]))
	}
	fmt.Println("report:", path)

	return checkErr
}

func writeCommitMD(dir, md string) (string, error) {
	if mkdirErr := os.MkdirAll(dir, 0o755); mkdirErr != nil {
		return "", fmt.Errorf("create %s: %w", dir, mkdirErr)
	}

	path := filepath.Join(dir, time.Now().UTC().Format("20060102-150405")+".md")
	if writeErr := os.WriteFile(path, []byte(md), 0o644); writeErr != nil {
		return "", fmt.Errorf("write %s: %w", path, writeErr)
	}

	return path, nil
}
