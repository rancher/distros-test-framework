package main

import (
	"context"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
	"github.com/rancher/distros-test-framework/internal/pkg/releasebot/triageeval"
	"github.com/rancher/distros-test-framework/internal/resources"
)

// runPreflight triages the built-in canary cases with the run's own triage before anything is triggered,
// so a broken sandbox or an unsafe model stops one run instead of failing every triage in it.
func runPreflight(ctx context.Context, triage releasebot.TriageFunc) error {
	resources.LogLevel("info", "triage preflight: triaging the canary cases (about $0.06)")
	res, preflightErr := triageeval.Preflight(ctx, triage)
	if preflightErr != nil {
		return preflightErr
	}

	for _, w := range res.Warnings {
		resources.LogLevel("warn", "triage preflight: %s", w)
	}
	if stopErr := res.Err(); stopErr != nil {
		return stopErr
	}
	resources.LogLevel("info", "triage preflight passed: %d canary cases, $%.2f", len(res.Trials), res.CostUSD)

	return nil
}
