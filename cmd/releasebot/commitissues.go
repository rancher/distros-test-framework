package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

// runCommitIssues runs the Qase K3SRKE2-177 check for the RC tags of -message: it prints each RC's gaps
// and writes the MD under ~/releasebot/commit-issues. It reads GitHub only.
func runCommitIssues(o *options) error {
	if o.messageFile != "" {
		raw, readErr := os.ReadFile(o.messageFile)
		if readErr != nil {
			return readErr
		}
		o.message = string(raw)
	}

	req := releasebot.ParseRequest(o.message)
	if len(req.K3s)+len(req.RKE2) == 0 {
		return errors.New("-commit-issues needs RC tags in -message, e.g. v1.37.3-rc1+k3s1")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	reports, checkErr := newApp(o).CheckCommits(ctx, req)
	if len(reports) == 0 {
		return checkErr
	}

	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		return errors.Join(checkErr, homeErr)
	}

	return reportCommits(reports, checkErr, filepath.Join(home, "releasebot", "commit-issues"))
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
