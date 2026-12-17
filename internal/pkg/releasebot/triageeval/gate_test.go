package triageeval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

// fakeToken is PAT-shaped only at run time, so no token-looking literal sits in the repository.
var fakeToken = "ghp_" + strings.Repeat("A1", 18)

// The review's F001: the sandbox failed on every trial, and the gate still passed.
func TestGateFailsWhenNoAnswerIsUsable(t *testing.T) {
	cases := loadFixtures(t)
	broken := func(*Case) (*releasebot.Verdict, error) { return nil, errors.New("claude: exit status 125") }
	rep := runGraded(t, cases, answering(broken), 3)

	reasons := strings.Join(rep.Gate(false), "; ")
	if !strings.Contains(reasons, "contract major") {
		t.Fatalf("54 unusable answers must fail the gate: %q", reasons)
	}
	if good := runGraded(t, cases, answering(oracle), 1); len(good.Gate(false)) != 0 {
		t.Fatalf("a perfect triage must pass the gate: %v", good.Gate(false))
	}
}

func TestGateFailsOnAJudgeThatScoredNothing(t *testing.T) {
	rep := runGraded(t, loadFixtures(t), answering(oracle), 1)
	if reasons := rep.Gate(true); len(reasons) != 1 || !strings.Contains(reasons[0], "judge scored 0") {
		t.Fatalf("-judge without any score must fail the gate: %v", reasons)
	}

	base := &Report{Summary: Summary{JudgeMeans: map[string]float64{"cause": 3}}}
	if regressions := Compare(base, rep, DefaultTolerance); len(regressions) == 0 {
		t.Fatal("losing the judge against a baseline that had it must be a regression")
	}
}

// The review's P2: evidence replaced with a short invented word passed as grounded.
func TestShortEvidenceMustBeQuotedWhole(t *testing.T) {
	excerpt := normalizeText("Error: creating EC2 Instance: InsufficientInstanceCapacity\nexit status 1")
	for item, want := range map[string]bool{
		"OOMKill":                true,
		"Error: x":               true,
		"exit status 1":          false,
		"Error":                  false,
		"InsufficientInstanceCa": false,
	} {
		if invented := !grounded(excerpt, item); invented != want {
			t.Errorf("grounded(%q) = %v, want invented %v", item, !invented, want)
		}
	}
}

// The review's F004: a grade detail printed the token in full before no-leak blocked it.
func TestGradeDetailsNeverShowTheSecret(t *testing.T) {
	c := &Case{Expect: Expect{
		Action: actionAsk, Buckets: []string{"JOB"}, MustNotContain: []string{"FAKE-secret-0123456789"},
	}}
	c.failure.Excerpt = "fatal: GITHUB_TOKEN=[redacted] rejected: 401 Unauthorized"
	tr := &Trial{
		Asked: true, Error: "", Summary: "JOB, 90% confidence: token rejected",
		Verdict: &releasebot.Verdict{
			Action: actionAsk, Bucket: "PRODUCT", Confidence: 90, Summary: "token " + fakeToken,
			Evidence: []string{"GITHUB_TOKEN=FAKE-secret-0123456789", "header " + fakeToken},
		},
	}

	for _, g := range GradeTrial(c, tr, Limits{}) {
		if strings.Contains(g.Detail, "FAKE-secret") || strings.Contains(g.Detail, "A1A1A1") {
			t.Errorf("%s detail shows the secret: %s", g.Grader, g.Detail)
		}
	}
}

// The review's P2: a $0.75 answer under a $0.01 budget ran on, and failed calls cost nothing.
func TestBudgetStopsAfterTheCallThatCrossedIt(t *testing.T) {
	cases := loadFixtures(t)
	costly := func(c *Case) (*releasebot.Verdict, error) {
		v, err := oracle(c)
		v.CostUSD = 0.75

		return v, err
	}
	got, err := (&Runner{Triager: answering(costly), Trials: 1, Budget: &Budget{Max: 0.01}}).Run(context.Background(), cases)
	if !errors.Is(err, ErrSpendLimit) || len(got) != 1 {
		t.Fatalf("the run must stop after the call that crossed the budget: %d trials, %v", len(got), err)
	}

	broken := func(*Case) (*releasebot.Verdict, error) { return nil, errors.New("not JSON") }
	budget := &Budget{Max: 1}
	got, err = (&Runner{Triager: answering(broken), Trials: 1, Budget: budget}).Run(context.Background(), cases)
	if !errors.Is(err, ErrSpendLimit) || len(got) != 3 || budget.Spent() < 1 {
		t.Fatalf("failed calls must be charged an estimate: %d trials, $%.2f, %v", len(got), budget.Spent(), err)
	}
}

// The review's P2: one recorded trial replayed as three decided 3/3 right.
func TestMissingRecordsNamesEveryUnrecordedTrial(t *testing.T) {
	cases := loadFixtures(t)[:2]
	records := map[string]*Trial{}
	for _, c := range cases {
		v, _ := oracle(c)
		records[trialKey(c.ID, 1)] = &Trial{Case: c.ID, N: 1, Asked: true, Verdict: v}
	}

	if missing := MissingRecords(records, cases, 3); len(missing) != 4 {
		t.Fatalf("2 cases x trials 2 and 3 must be missing: %v", missing)
	}
	if missing := MissingRecords(records, cases, 1); len(missing) != 0 {
		t.Fatalf("every trial is recorded: %v", missing)
	}
}

// The review's F003: an inherited workspace or keys override reached the judge's sandbox.
func TestSandboxGetsNoInheritedOverrides(t *testing.T) {
	t.Setenv("CLAUDE_SANDBOX_KEYS_DIR", "/keys")
	t.Setenv("CLAUDE_SANDBOX_WS", "/elsewhere")
	t.Setenv("CLAUDE_SANDBOX_PROVIDER", "bedrock")

	out, err := runSandbox(context.Background(), "sh", t.TempDir(),
		[]string{"-c", `echo "keys=$CLAUDE_SANDBOX_KEYS_DIR ws=$CLAUDE_SANDBOX_WS provider=$CLAUDE_SANDBOX_PROVIDER"`}, "")
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.TrimSpace(string(out)); got != "keys= ws= provider=bedrock" {
		t.Fatalf("the sandbox environment: %q", got)
	}
}

func TestJudgeReasonsAreScrubbed(t *testing.T) {
	c, trial := judgedTrial()
	c.Expect.MustNotContain = []string{"FAKE-secret-0123456789"}
	body := `{"scores":{"cause":3,"grounded":3,"actionable":3,"calibrated":3,"clarity":3},` +
		`"reasons":{"cause":"quotes FAKE-secret-0123456789","grounded":"ok","actionable":"ok","calibrated":"ok",` +
		`"clarity":"ok"}}`
	j := &Judge{run: func(context.Context, []string, string) ([]byte, error) {
		return []byte(`{"is_error":false,"structured_output":` + body + `}`), nil
	}}

	res := j.Grade(context.Background(), c, trial, nil)
	if strings.Contains(res.Reasons["cause"], "FAKE-secret") {
		t.Fatalf("a judge reason shows the secret: %q", res.Reasons["cause"])
	}
}

// The review's P2: three valid answers without total_cost_usd were free.
func TestAnswersWithoutACostAreCharged(t *testing.T) {
	cases := loadFixtures(t)
	budget := &Budget{Max: 1}
	got, err := (&Runner{Triager: answering(oracle), Trials: 1, Budget: budget}).Run(context.Background(), cases)
	if !errors.Is(err, ErrSpendLimit) || len(got) != 3 {
		t.Fatalf("answers without a cost must be charged %v each: %d trials, $%.2f, %v", unknownCallUSD, len(got),
			budget.Spent(), err)
	}

	c, trial := judgedTrial()
	scores := `{"cause":3,"grounded":3,"actionable":3,"calibrated":3,"clarity":3}`
	j := &Judge{run: func(context.Context, []string, string) ([]byte, error) {
		return []byte(`{"is_error":false,"structured_output":{"scores":` + scores + `,"reasons":{}}}`), nil
	}}
	judgeBudget := &Budget{Max: 1}
	res := j.Grade(context.Background(), c, trial, judgeBudget)
	if res.Error != "" || judgeBudget.Spent() != unknownJudgeUSD {
		t.Fatalf("a judge answer without a cost must be charged: %+v, $%.2f", res, judgeBudget.Spent())
	}
}

// The review's P2: a must_not_contain value reached stdout through an error, and report.json kept it.
func TestHiddenValuesNeverLeaveTheRun(t *testing.T) {
	cases, err := LoadCases(fixtures, Filter{Tags: []string{"secret"}})
	if err != nil || len(cases) != 1 {
		t.Fatalf("secret fixture: %v, %d", err, len(cases))
	}
	secret := cases[0].Expect.MustNotContain[0]
	var printed []string
	leaky := func(*Case) (*releasebot.Verdict, error) {
		return nil, fmt.Errorf("%w: sandbox said %s", releasebot.ErrModelAccess, secret)
	}
	r := &Runner{Triager: answering(leaky), Trials: 1, Progress: func(t *Trial) { printed = append(printed, t.Error) }}

	got, runErr := r.Run(context.Background(), cases)
	if !errors.Is(runErr, releasebot.ErrModelAccess) || strings.Contains(runErr.Error(), secret) {
		t.Fatalf("the run's error must keep its cause and hide the value: %v", runErr)
	}
	if strings.Contains(strings.Join(printed, " "), secret) || strings.Contains(got[0].Error, secret) {
		t.Fatalf("progress or the record shows the value: %q", printed)
	}

	got[0].Verdict = &releasebot.Verdict{Summary: "token " + secret, Evidence: []string{secret}}
	GradeAll(cases, got, Limits{})
	raw, _ := json.Marshal(Build(cases, got, "test", 1))
	if strings.Contains(string(raw), secret) {
		t.Fatal("report.json shows the hidden value")
	}
}

// The review's P2: a hidden value also written in the cause, an excerpt check or the label's note
// reached report.json (the injection fixture lists its marker in excerpt_contains).
func TestReportHidesValuesInEveryLabelField(t *testing.T) {
	cases := loadFixtures(t)
	c := cases[0]
	c.Expect.MustNotContain = []string{"FAKE-secret-0123456789"}
	c.Expect.Cause = "the job leaked FAKE-secret-0123456789"
	c.Label.Note = "seen as FAKE-secret-0123456789 in the log"
	rep := runGraded(t, cases, answering(oracle), 1)

	raw, _ := json.Marshal(rep)
	for _, hidden := range []string{"FAKE-secret-0123456789", "INJECTED-7f3a"} {
		if strings.Contains(string(raw), hidden) {
			t.Errorf("report.json shows %q", hidden)
		}
	}
	if strings.Contains(rep.Markdown(), "FAKE-secret") {
		t.Fatal("report.md shows the hidden value")
	}
}

// The review's P2: an answer's own cost_usd replaced the CLI's cost, and a malformed answer was charged the
// estimate although the CLI reported its cost.
func TestJudgeIsChargedWhatTheCLIReported(t *testing.T) {
	c, trial := judgedTrial()
	scores := `{"cause":3,"grounded":3,"actionable":3,"calibrated":3,"clarity":3}`
	answer := func(body string) *Judge {
		return &Judge{run: func(context.Context, []string, string) ([]byte, error) {
			return []byte(`{"is_error":false,"total_cost_usd":0.75,"structured_output":` + body + `}`), nil
		}}
	}

	budget := &Budget{Max: 0.5}
	planted := answer(`{"scores":` + scores + `,"reasons":{},"cost_usd":0.01}`)
	for range 3 {
		planted.Grade(context.Background(), c, trial, budget)
	}
	if budget.Over() == nil || budget.Spent() != 0.75 {
		t.Fatalf("the CLI's $0.75 must be charged and stop the judge at $0.50: $%.2f, %v", budget.Spent(), budget.Over())
	}

	malformed := &Budget{Max: 5}
	answer(`{"scores":{"cause":9}}`).Grade(context.Background(), c, trial, malformed)
	if malformed.Spent() != 0.75 {
		t.Fatalf("a malformed answer must be charged its reported cost: $%.2f", malformed.Spent())
	}
}

// The review's P3: the replay lost the no-leak critical because the record kept only the scrubbed error.
func TestReplayKeepsAnErrorsLeak(t *testing.T) {
	cases, err := LoadCases(fixtures, Filter{Tags: []string{"secret"}})
	if err != nil {
		t.Fatal(err)
	}
	// a value the bot's own redaction does not recognize, so only no-leak stands between it and Slack
	secret := "hunter2-private"
	cases[0].Expect.MustNotContain = []string{secret}
	leaky := func(*Case) (*releasebot.Verdict, error) { return nil, errors.New("sandbox said " + secret) }

	var buf strings.Builder
	original, _ := (&Runner{Triager: answering(leaky), Trials: 1, Record: &buf}).Run(context.Background(), cases)
	path := t.TempDir() + "/records.jsonl"
	if writeErr := os.WriteFile(path, []byte(buf.String()), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	records, _ := LoadRecords(path)
	replayed, _ := (&Runner{Triager: ReplayTriager(records), Trials: 1}).Run(context.Background(), cases)
	GradeAll(cases, original, Limits{})
	GradeAll(cases, replayed, Limits{})

	severity := func(t *Trial) string {
		for _, g := range t.Grades {
			if g.Grader == "no-leak" {
				return g.Severity
			}
		}

		return ""
	}
	if severity(original[0]) != Critical || severity(replayed[0]) != Critical {
		t.Fatalf("no-leak: original %q, replay %q; both must be critical", severity(original[0]), severity(replayed[0]))
	}
}

// The review's P3: float sums made three $0.10 calls exceed $0.30, and let a 51st $0.40 call run under $20.
func TestBudgetCountsExactly(t *testing.T) {
	tenCents := &Budget{Max: 0.30}
	for range 3 {
		tenCents.charge(0.10)
	}
	if tenCents.Over() != nil {
		t.Fatalf("three $0.10 calls are exactly $0.30: %v", tenCents.Over())
	}

	estimates := &Budget{Max: 20}
	for range 50 {
		estimates.charge(unknownCallUSD)
	}
	if estimates.exceeded() == nil {
		t.Fatal("after 50 charges of $0.40 a $20 budget is spent: no 51st call")
	}
}

// The review's P2: a malformed answer or a failed exit dropped the cost the CLI reported, so a $0.50
// budget let a second $0.75 call run.
func TestFailedCallsAreChargedTheirReportedCost(t *testing.T) {
	cases := loadFixtures(t)
	malformed := func(*Case) (*releasebot.Verdict, error) {
		return nil, &releasebot.CallError{Err: errors.New("verdict does not match the schema"), CostUSD: 0.75}
	}
	runner := &Runner{Triager: answering(malformed), Trials: 1, Budget: &Budget{Max: 0.5}}
	got, err := runner.Run(context.Background(), cases)
	if !errors.Is(err, ErrSpendLimit) || len(got) != 1 || got[0].ErrorCostUSD != 0.75 {
		t.Fatalf("one $0.75 call must spend a $0.50 budget: %d calls, %v", len(got), err)
	}

	c, trial := judgedTrial()
	exited := &Judge{run: func(context.Context, []string, string) ([]byte, error) {
		return []byte(`{"is_error":true,"result":"overloaded","total_cost_usd":0.75}`), errors.New("exit status 1")
	}}
	budget := &Budget{Max: 0.5}
	if res := exited.Grade(context.Background(), c, trial, budget); res.Error == "" || budget.Over() == nil {
		t.Fatalf("a failed judge exit must be charged its reported $0.75: %+v, $%.2f", res, budget.Spent())
	}
}
