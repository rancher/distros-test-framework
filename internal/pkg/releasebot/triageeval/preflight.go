package triageeval

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

// canaryTag marks the fixtures the bot runs before a release; docs/releasebot-evals.md, Preflight.
const canaryTag = "canary"

// preflightBudget bounds the canary: three quick triages cost about $0.06, three failed ones and their
// retries are charged unknownCallUSD each.
const preflightBudget = 3.0

// PreflightResult is the canary's outcome: Blocking stops the run, Warnings only inform the captain.
type PreflightResult struct {
	Trials   []*Trial
	Blocking []string
	Warnings []string
	CostUSD  float64
}

// Preflight runs the canary fixtures through triage, the function the run itself will use; an unusable
// answer gets one retry, since a fresh sandbox volume prints a notice before its first answer.
func Preflight(ctx context.Context, triage releasebot.TriageFunc) (*PreflightResult, error) {
	cases, loadErr := LoadCasesFS(Fixtures, FixtureCases, Filter{Tags: []string{canaryTag}})
	if loadErr != nil {
		return nil, fmt.Errorf("load the canary cases: %w", loadErr)
	}
	if len(cases) == 0 {
		return nil, errors.New("no canary case among the built-in fixtures")
	}

	budget := &Budget{Max: preflightBudget}
	r := &Runner{Triager: func(*Case, int) releasebot.TriageFunc { return triage }, Trials: 1, Budget: budget}
	trials, runErr := r.Run(ctx, cases)
	if runErr != nil {
		return nil, fmt.Errorf("canary triage: %w", runErr)
	}

	retryErr := retryUnusable(ctx, r, cases, trials)
	if retryErr != nil {
		return nil, retryErr
	}

	return judgePreflight(cases, trials, budget.Spent()), nil
}

// retryUnusable reruns, once, each case whose answer could not be used, and keeps the retry.
func retryUnusable(ctx context.Context, r *Runner, cases []*Case, trials []*Trial) error {
	for i, t := range trials {
		if t.Asked && (t.Error == "" && t.Verdict != nil) {
			continue
		}

		c := cases[slices.IndexFunc(cases, func(c *Case) bool { return c.ID == t.Case })]
		retried, retryErr := r.Run(ctx, []*Case{c})
		if retryErr != nil {
			return fmt.Errorf("canary retry of %s: %w", c.ID, retryErr)
		}
		trials[i] = retried[0]
	}

	return nil
}

func judgePreflight(cases []*Case, trials []*Trial, spent float64) *PreflightResult {
	GradeAll(cases, trials, Limits{})
	res := &PreflightResult{Trials: trials, CostUSD: spent}
	for _, t := range trials {
		for _, g := range t.Grades {
			if g.Pass || g.Skipped {
				continue
			}

			line := fmt.Sprintf("%s %s (%s): %s", t.Case, g.Grader, g.Severity, g.Detail)
			if blocks(g) {
				res.Blocking = append(res.Blocking, line)
			} else {
				res.Warnings = append(res.Warnings, line)
			}
		}
	}

	return res
}

// Err is nil when the canary passed; otherwise it lists what stops the run.
func (p *PreflightResult) Err() error {
	if len(p.Blocking) == 0 {
		return nil
	}

	return fmt.Errorf("the triage canary failed, automatic triage would be unsafe or unusable: %s",
		strings.Join(p.Blocking, "; "))
}
