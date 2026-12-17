package main

import (
	"errors"
	"os"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
	"github.com/rancher/distros-test-framework/internal/resources"
)

// main picks the mode from the flags (see options.go) and runs it.
func main() {
	o := parseFlags()

	if (len(o.skipPhases) != 0 || len(o.skipJobNames) != 0) &&
		(o.resume || o.listen || o.bumps || o.bumpsPost != "" || o.commitIssues || o.validate ||
			o.triageBroker || o.triageBuild != "") {
		resources.LogLevel("error", "-skip-phase and -skip-job apply only to a new release plan")
		os.Exit(1)
	}

	runFn := run
	switch {
	// wins over -listen: a deploy check must never connect to Slack
	case o.validate:
		runFn = validateMatrix
	case o.triageBroker:
		runFn = runBroker
	case o.triageBuild != "":
		runFn = runTriageBuild
	case o.listen:
		runFn = runListen
	case o.bumps || o.bumpsPost != "":
		runFn = runBumps
	case o.commitIssues:
		runFn = runCommitIssues
	}
	if err := runFn(o); err != nil {
		if errors.Is(err, releasebot.ErrInterrupted) {
			// saved for -resume, as the terminal said: not an error to log
			os.Exit(130)
		}
		resources.LogLevel("error", "releasebot: %v", err)
		if errors.Is(err, releasebot.ErrModelAccess) {
			// releasebot-triage@.service does not restart on it: a person signs in first
			os.Exit(77)
		}
		os.Exit(1)
	}
}
