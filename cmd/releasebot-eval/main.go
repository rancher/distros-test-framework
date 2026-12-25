// releasebot-eval runs the release bot's triage evals (docs/releasebot-evals.md).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot/triageeval"
)

const usage = `usage: releasebot-eval run [flags]       run the cases through the bot's quick triage and grade them
       releasebot-eval harvest [flags]   draft private cases from a captain's labeled builds
Run either with -h for its flags; docs/releasebot-evals.md explains suites, graders and rubrics.`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(os.Stderr, usage)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch args[0] {
	case "run":
		err = runCommand(ctx, args[1:])
	case "harvest":
		err = harvestCommand(ctx, args[1:])
	default:
		_, _ = fmt.Fprintln(os.Stderr, usage)
		return 2
	}

	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "releasebot-eval:", err)
		return 1
	}

	return 0
}

// errFailed is a run that finished but failed its gates; the report says why.
var errFailed = errors.New("the run failed its gates")

func runCommand(ctx context.Context, args []string) error {
	o, parseErr := parseRunFlags(args)
	if parseErr != nil {
		return parseErr
	}

	cases, loadErr := loadRunCases(o)
	if loadErr != nil {
		return loadErr
	}

	triager, name, triagerErr := o.triager(cases)
	if triagerErr != nil {
		return triagerErr
	}

	out, records, outErr := openRun(o.out)
	if outErr != nil {
		return outErr
	}
	defer records.Close()

	// A replay spends nothing on the triage; the judge, when asked for, spends from the same budget.
	budget := &triageeval.Budget{Max: o.maxSpend}
	runner := &triageeval.Runner{Triager: triager, Trials: o.trials, Record: records, Progress: progress}
	if o.replay == "" {
		runner.Budget = budget
	}
	trials, runErr := runner.Run(ctx, cases)

	triageeval.GradeAll(cases, trials, triageeval.Limits{MaxCostUSD: o.maxCost, MaxSeconds: o.maxSeconds})
	if o.judge {
		judgeTrials(ctx, o, cases, trials, budget)
	}

	// The judge's last call can cross the budget too; checked before the report, which must say so.
	if runErr == nil {
		runErr = budget.Over()
	}

	report := triageeval.Build(cases, trials, name, o.trials)
	gateErr := finish(o, out, report, runErr)

	return errors.Join(runErr, gateErr)
}

func loadRunCases(o *runOptions) ([]*triageeval.Case, error) {
	filter := triageeval.Filter{Suites: o.suites, Tags: o.tags}
	source := o.cases
	var cases []*triageeval.Case
	var loadErr error
	if o.fixtures {
		source = "the built-in fixtures"
		cases, loadErr = triageeval.LoadCasesFS(triageeval.Fixtures, triageeval.FixtureCases, filter)
	} else {
		cases, loadErr = triageeval.LoadCases(o.cases, filter)
	}
	if loadErr != nil {
		return nil, loadErr
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("no case in %s matches the filter", source)
	}

	return cases, nil
}

func judgeTrials(ctx context.Context, o *runOptions, cases []*triageeval.Case, trials []*triageeval.Trial,
	budget *triageeval.Budget,
) {
	// The sandbox mounts only directories under $HOME, and each new one gets its own state volume.
	dirErr := emptyDir(o.judgeWorkspace)
	if dirErr != nil {
		_, _ = fmt.Fprintln(os.Stderr, "judge skipped:", dirErr)
		return
	}

	j := &triageeval.Judge{
		Command: o.triageCmd, Model: o.judgeModel, Timeout: o.quickTimeout + time.Minute, Dir: o.judgeWorkspace,
	}
	triageeval.JudgeAll(ctx, j, cases, trials, o.judgeTrials, budget)
}

// emptyDir creates dir, private, and refuses one with files in it: the judge must read nothing.
func emptyDir(dir string) error {
	mkdirErr := os.MkdirAll(dir, 0o700) //nolint:gosec // the operator's own -judge-workspace
	if mkdirErr != nil {
		return fmt.Errorf("create judge workspace %s: %w", dir, mkdirErr)
	}

	entries, readErr := os.ReadDir(dir) //nolint:gosec // the operator's own -judge-workspace
	if readErr != nil {
		return fmt.Errorf("read judge workspace %s: %w", dir, readErr)
	}
	if len(entries) > 0 {
		return fmt.Errorf("judge workspace %s must be empty, it has %d entries", dir, len(entries))
	}

	return nil
}

func progress(t *triageeval.Trial) {
	verdict := "no verdict: " + t.Error
	if t.Verdict != nil {
		verdict = fmt.Sprintf("%s %s %d%% $%.2f %ds", t.Verdict.Action, t.Verdict.Bucket, t.Verdict.Confidence,
			t.Verdict.CostUSD, t.Verdict.Seconds)
	}
	fmt.Printf("%s#%d rerun=%v (%s)\n", t.Case, t.N, t.Rerun, verdict)
}

// openRun creates the run's private directory and a new records.jsonl; it never overwrites a run's records.
func openRun(dir string) (string, *os.File, error) {
	mkdirErr := os.MkdirAll(dir, 0o700)
	if mkdirErr != nil {
		return "", nil, fmt.Errorf("create run directory %s: %w", dir, mkdirErr)
	}

	path := filepath.Join(dir, "records.jsonl")
	records, openErr := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // the operator's -out
	if openErr != nil {
		return "", nil, fmt.Errorf("create %s (a run's records are never overwritten; pick another -out): %w",
			path, openErr)
	}

	return dir, records, nil
}

// finish writes the report and returns errFailed when the gate fails (Report.Gate) or a metric regressed.
func finish(o *runOptions, out string, report *triageeval.Report, stopped error) error {
	var regressions []string
	if o.baseline != "" {
		base, baseErr := readReport(o.baseline)
		if baseErr != nil {
			return baseErr
		}
		regressions = triageeval.Compare(base, report, triageeval.DefaultTolerance)
	}

	gate := report.Gate(o.judge)
	if stopped != nil {
		reason := "the run stopped early: " + stopped.Error()
		gate = append(gate, reason)
		report.Review = append([]string{"[stopped] " + reason}, report.Review...)
	}

	raw, marshalErr := json.MarshalIndent(report, "", "  ")
	if marshalErr != nil {
		return fmt.Errorf("encode report: %w", marshalErr)
	}
	md := report.Markdown()
	if len(gate) > 0 {
		md += "\n## Gate failures\n\n- " + strings.Join(gate, "\n- ") + "\n"
	}
	if len(regressions) > 0 {
		md += "\n## Regressions against " + o.baseline + "\n\n- " + strings.Join(regressions, "\n- ") + "\n"
	}
	writeErr := errors.Join(
		os.WriteFile(filepath.Join(out, "report.json"), raw, 0o600),      //nolint:gosec // the operator's -out
		os.WriteFile(filepath.Join(out, "report.md"), []byte(md), 0o600), //nolint:gosec // the operator's -out
	)
	if writeErr != nil {
		return fmt.Errorf("write report in %s: %w", out, writeErr)
	}

	s := report.Summary
	fmt.Printf("\ndecision %d/%d, critical %d, major %d, $%.2f; report: %s\n", s.Decision.Pass, s.Decision.Total,
		s.Severities[triageeval.Critical], s.Severities[triageeval.Major], s.CostUSD, filepath.Join(out, "report.md"))

	failed := slices.Concat(gate, regressions)
	if len(failed) > 0 {
		return fmt.Errorf("%w: %s", errFailed, strings.Join(failed, "; "))
	}

	return nil
}

func readReport(path string) (*triageeval.Report, error) {
	raw, readErr := os.ReadFile(path) //nolint:gosec // the operator's own -baseline report
	if readErr != nil {
		return nil, fmt.Errorf("read baseline %s: %w", path, readErr)
	}

	var r triageeval.Report
	decodeErr := json.Unmarshal(raw, &r)
	if decodeErr != nil {
		return nil, fmt.Errorf("decode baseline %s: %w", path, decodeErr)
	}

	return &r, nil
}
