package triageeval

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

// TriagerFor returns the model call for one trial of a case: the production ClaudeTriage, a replay or a fake.
type TriagerFor func(c *Case, trial int) releasebot.TriageFunc

// Trial is one pass of a case through the bot's quick triage, with its grades once graded.
type Trial struct {
	Case    string              `json:"case"`
	Suite   string              `json:"suite"`
	N       int                 `json:"trial"`
	Asked   bool                `json:"asked"`
	Verdict *releasebot.Verdict `json:"verdict,omitempty"`
	Error   string              `json:"error,omitempty"`
	// RawError is the call's error as it was: records.jsonl keeps it so a replay rebuilds the same decision.
	RawError string `json:"raw_error,omitempty"`
	// ErrorCostUSD is what a failed call cost, as the CLI reported it (releasebot.CallError).
	ErrorCostUSD float64      `json:"error_cost_usd,omitempty"`
	Rerun        bool         `json:"rerun"`
	Summary      string       `json:"summary"`
	Grades       []Grade      `json:"grades,omitempty"`
	Judge        *JudgeResult `json:"judge,omitempty"`
}

// Budget stops a run before it spends more than Max dollars on model calls (0: no limit). It counts whole
// micro-dollars, so repeated charges add up exactly (three $0.10 calls are $0.30, not a hair more).
type Budget struct {
	Max    float64
	micros int64
}

const microsPerUSD = 1_000_000

func toMicros(usd float64) int64 {
	return int64(math.Round(usd * microsPerUSD))
}

// Spent is what the budget was charged, in dollars.
func (b *Budget) Spent() float64 {
	if b == nil {
		return 0
	}

	return float64(b.micros) / microsPerUSD
}

// ErrSpendLimit stops a run whose model calls reached the budget.
var ErrSpendLimit = errors.New("spend limit reached")

// Runner runs every case Trials times, one model call at a time as the broker does.
type Runner struct {
	Triager TriagerFor
	Trials  int
	Budget  *Budget
	// Record receives each trial as one JSON line when it finishes, so a stopped run can be replayed.
	Record   io.Writer
	Progress func(t *Trial)
}

func (b *Budget) exceeded() error {
	if b == nil || b.Max <= 0 || b.micros < toMicros(b.Max) {
		return nil
	}

	return fmt.Errorf("%w: $%.2f of $%.2f", ErrSpendLimit, b.Spent(), b.Max)
}

// Over reports a budget the last call exceeded; callers check it after their final call too.
func (b *Budget) Over() error {
	if b == nil || b.Max <= 0 || b.micros <= toMicros(b.Max) {
		return nil
	}

	return fmt.Errorf("%w: spent $%.2f of $%.2f", ErrSpendLimit, b.Spent(), b.Max)
}

// unknownCallUSD is charged for a call that returned no verdict, hence no cost: the high end of a quick triage.
const unknownCallUSD = 0.40

// spent is what a trial's call cost as the CLI reported it, for a verdict or a failed call, or an estimate
// when the call reported no cost.
func (t *Trial) spent() float64 {
	switch {
	case t.Verdict != nil && t.Verdict.CostUSD > 0:
		return t.Verdict.CostUSD
	case t.ErrorCostUSD > 0:
		return t.ErrorCostUSD
	case t.Asked:
		return unknownCallUSD
	default:
		return 0
	}
}

func (b *Budget) charge(usd float64) {
	if b != nil {
		b.micros += toMicros(usd)
	}
}

// Run returns the trials it finished; on an error (budget, cancellation, recording) they are partial.
func (r *Runner) Run(ctx context.Context, cases []*Case) ([]*Trial, error) {
	var trials []*Trial
	for _, c := range cases {
		for n := 1; n <= max(r.Trials, 1); n++ {
			if stopErr := errors.Join(ctx.Err(), r.Budget.exceeded()); stopErr != nil {
				return trials, fmt.Errorf("stopped after %d trials: %w", len(trials), stopErr)
			}

			t, accessErr := r.runTrial(ctx, c, n)
			trials = append(trials, t)
			r.Budget.charge(t.spent())

			recordErr := r.record(t)
			if recordErr != nil {
				return trials, recordErr
			}
			if accessErr != nil {
				return trials, fmt.Errorf("stopped after %d trials, every call would fail the same way: %w",
					len(trials), accessErr)
			}
			if overErr := r.Budget.Over(); overErr != nil {
				return trials, fmt.Errorf("stopped after %d trials: %w", len(trials), overErr)
			}
		}
	}

	return trials, nil
}

// runTrial uses the bot's own Quick path, as the laptop CLI runs it, with the model call recorded.
// Its error is a model access failure (sign-in, budget), which no further trial would get past.
func (r *Runner) runTrial(ctx context.Context, c *Case, n int) (*Trial, error) {
	rec := &recorder{triage: r.Triager(c, n)}
	ft := &releasebot.FailureTriage{
		Log:    func(context.Context, string) (string, error) { return c.logText, nil },
		Broker: &releasebot.LocalTriage{Triage: rec.call},
	}
	d := ft.Quick(ctx, c.outcome())

	t := &Trial{
		Case: c.ID, Suite: c.Suite, N: n, Asked: rec.calls > 0, Verdict: rec.verdict, Rerun: d.Rerun, Summary: d.Summary,
	}
	// The error text can quote the model or the log: scrub it here, before records, reports or a terminal.
	var scrubbed error
	if rec.err != nil {
		scrubbed = &scrubbedError{msg: Scrub(rec.err.Error(), c.hidden()), err: rec.err}
		t.Error, t.RawError = scrubbed.Error(), rec.err.Error()
		if callErr, ok := errors.AsType[*releasebot.CallError](rec.err); ok {
			t.ErrorCostUSD = callErr.CostUSD
		}
	}
	if r.Progress != nil {
		r.Progress(t)
	}

	if errors.Is(rec.err, releasebot.ErrModelAccess) {
		return t, scrubbed
	}

	return t, nil
}

func (r *Runner) record(t *Trial) error {
	if r.Record == nil {
		return nil
	}

	line, marshalErr := json.Marshal(t)
	if marshalErr != nil {
		return fmt.Errorf("encode trial %s#%d: %w", t.Case, t.N, marshalErr)
	}
	_, writeErr := r.Record.Write(append(line, '\n'))
	if writeErr != nil {
		return fmt.Errorf("record trial %s#%d: %w", t.Case, t.N, writeErr)
	}

	return nil
}

// scrubbedError shows a scrubbed message and keeps the cause for errors.Is (ErrModelAccess).
type scrubbedError struct {
	msg string
	err error
}

func (e *scrubbedError) Error() string { return e.msg }

func (e *scrubbedError) Unwrap() error { return e.err }

type recorder struct {
	triage  releasebot.TriageFunc
	calls   int
	verdict *releasebot.Verdict
	err     error
}

func (r *recorder) call(ctx context.Context, req *releasebot.TriageRequest) (*releasebot.Verdict, error) {
	r.calls++
	r.verdict, r.err = r.triage(ctx, req)

	return r.verdict, r.err
}

// outcome is the failed build as the scheduler hands it to triage; only mower builds are triaged.
func (c *Case) outcome() *releasebot.Outcome {
	result := c.Job.Result
	if result == "" {
		result = "FAILURE"
	}
	url := c.Job.BuildURL
	if url == "" {
		url = "https://jenkins.invalid/job/" + c.Job.Name + "/1/"
	}

	job := releasebot.JenkinsJob{
		Name: c.Job.Name, Controller: "mower", Path: c.Job.Path, Product: c.Job.Product,
		Version: c.Job.Version, Attempt: max(c.Job.Attempt, 1) - 1,
	}

	return &releasebot.Outcome{Job: job, BuildURL: url, Result: result}
}

// LiveTriager is the production model call for every trial.
func LiveTriager(ct *releasebot.ClaudeTriage) TriagerFor {
	return func(*Case, int) releasebot.TriageFunc { return ct.Triage }
}

// ReplayTriager answers each trial with the verdict (or error) recorded for it, without a model call.
func ReplayTriager(records map[string]*Trial) TriagerFor {
	return func(c *Case, n int) releasebot.TriageFunc {
		return func(context.Context, *releasebot.TriageRequest) (*releasebot.Verdict, error) {
			rec := records[trialKey(c.ID, n)]
			switch {
			case rec == nil || !rec.Asked:
				return nil, fmt.Errorf("no recorded verdict for %s trial %d", c.ID, n)
			case rec.RawError != "":
				return nil, withRecordedCost(errors.New(rec.RawError), rec.ErrorCostUSD)
			case rec.Error != "":
				return nil, withRecordedCost(errors.New(rec.Error), rec.ErrorCostUSD)
			case rec.Verdict == nil:
				return nil, fmt.Errorf("recorded trial %s#%d has neither verdict nor error", c.ID, n)
			}

			v := *rec.Verdict

			return &v, nil
		}
	}
}

// withRecordedCost gives a replayed failure the cost its call reported, so the report's cost matches the run.
func withRecordedCost(err error, cost float64) error {
	if cost <= 0 {
		return err
	}

	return &releasebot.CallError{Err: err, CostUSD: cost}
}

// LoadRecords reads a run's records.jsonl into trials keyed by case and trial number.
func LoadRecords(path string) (map[string]*Trial, error) {
	f, openErr := os.Open(path)
	if openErr != nil {
		return nil, fmt.Errorf("open records %s: %w", path, openErr)
	}
	defer f.Close()

	records := map[string]*Trial{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for line := 1; scanner.Scan(); line++ {
		var t Trial
		decodeErr := json.Unmarshal(scanner.Bytes(), &t)
		if decodeErr != nil {
			return nil, fmt.Errorf("decode records %s line %d: %w", path, line, decodeErr)
		}
		records[trialKey(t.Case, t.N)] = &t
	}

	return records, scanner.Err()
}

func trialKey(id string, n int) string {
	return fmt.Sprintf("%s#%d", id, n)
}
