package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
	"github.com/rancher/distros-test-framework/internal/pkg/releasebot/triageeval"
)

// recordRun records one trial of every fixture case answered by answer, and returns the run directory.
func recordRun(t *testing.T, answer func(c *triageeval.Case) (*releasebot.Verdict, error)) string {
	t.Helper()
	cases, loadErr := triageeval.LoadCasesFS(triageeval.Fixtures, triageeval.FixtureCases, triageeval.Filter{})
	if loadErr != nil {
		t.Fatal(loadErr)
	}

	dir := t.TempDir()
	f, openErr := os.Create(filepath.Join(dir, "records.jsonl"))
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer f.Close()

	triager := func(c *triageeval.Case, _ int) releasebot.TriageFunc {
		return func(context.Context, *releasebot.TriageRequest) (*releasebot.Verdict, error) { return answer(c) }
	}
	runner := &triageeval.Runner{Triager: triager, Trials: 1, Record: f}
	if _, runErr := runner.Run(context.Background(), cases); runErr != nil {
		t.Fatal(runErr)
	}

	return dir
}

// label answers each case with its own label, as a perfect triage would.
func label(c *triageeval.Case) (*releasebot.Verdict, error) {
	v := &releasebot.Verdict{
		Action: c.Expect.Action, Bucket: c.Expect.Buckets[0], Confidence: 70,
		Summary:  "The excerpt shows it. A person decides.",
		Evidence: c.Expect.ExcerptContains[len(c.Expect.ExcerptContains)-1:],
	}
	if c.Expect.Action == "rerun" {
		v.Confidence = 95
	}

	return v, nil
}

func TestRunPassesAGoodReplayAndFailsAnUnusableOne(t *testing.T) {
	good := recordRun(t, label)
	if err := runCommand(context.Background(), []string{
		"-fixtures", "-trials", "1", "-replay", good, "-out", filepath.Join(t.TempDir(), "run"),
	}); err != nil {
		t.Fatalf("a perfect triage must pass: %v", err)
	}

	broken := recordRun(t, func(*triageeval.Case) (*releasebot.Verdict, error) {
		return nil, errors.New("claude: exit status 125")
	})
	out := filepath.Join(t.TempDir(), "run")
	err := runCommand(context.Background(), []string{"-fixtures", "-trials", "1", "-replay", broken, "-out", out})
	md, _ := os.ReadFile(filepath.Join(out, "report.md"))
	if !errors.Is(err, errFailed) || !strings.Contains(err.Error(), "contract major") ||
		!strings.Contains(string(md), "## Gate failures") {
		t.Fatalf("a triage that never answers must fail the gate and say why: %v", err)
	}
}

func TestReplayRefusesItsOwnDirectoryAndUnrecordedTrials(t *testing.T) {
	good := recordRun(t, label)
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"same directory": {
			[]string{"-fixtures", "-trials", "1", "-replay", good, "-out", good}, "-out must be a new directory",
		},
		"more trials": {
			[]string{"-fixtures", "-trials", "3", "-replay", good, "-out", filepath.Join(t.TempDir(), "r")},
			"no verdict for 36 trials",
		},
	} {
		err := runCommand(context.Background(), tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}

	if lines, _ := os.ReadFile(filepath.Join(good, "records.jsonl")); strings.Count(string(lines), "\n") != 18 {
		t.Fatalf("the replayed run's records must stay intact: %d lines", strings.Count(string(lines), "\n"))
	}
}

func TestOpenRunNeverOverwritesRecords(t *testing.T) {
	dir := t.TempDir()
	_, f, err := openRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := f.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}

	if _, _, again := openRun(dir); again == nil {
		t.Fatal("a second run into the same directory must be refused")
	}
}

func TestHarvestSendsTheCredentialOnlyToTheController(t *testing.T) {
	matrix := filepath.Join("..", "..", "config", "releasebot", "matrix.yaml")
	base, err := controllerURL("mower", "", matrix)
	if err != nil || base != "https://mower.jenkins.qa.rancher.space" {
		t.Fatalf("the matrix's mower URL: %q, %v", base, err)
	}
	if _, httpErr := controllerURL("mower", "http://mower.example", matrix); httpErr == nil {
		t.Fatal("a plain-http override must be refused")
	}

	client := releasebot.NewJenkins(base, "user", "token")
	_, fetchErr := client.ConsoleText(context.Background(), "http://evil.example/job/x/1/")
	if fetchErr == nil || !strings.Contains(fetchErr.Error(), "refusing to send the jenkins credential") {
		t.Fatalf("a labeled build on another host must not get the credential: %v", fetchErr)
	}
}

func TestJudgeWorkspaceMustBeEmpty(t *testing.T) {
	dir := t.TempDir()
	if err := emptyDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := emptyDir(dir); err == nil {
		t.Fatal("a judge workspace with files must be refused")
	}
}

// The review's P2: the judge's last call crossed the budget and the command still succeeded.
func TestTheJudgesLastCallIsHeldToTheBudget(t *testing.T) {
	good := recordRun(t, label)
	judge := filepath.Join(t.TempDir(), "claude-sandbox")
	envelope := `{"is_error":false,"total_cost_usd":0.75,"structured_output":{"scores":` +
		`{"cause":3,"grounded":3,"actionable":3,"calibrated":3,"clarity":3},"reasons":{}}}`
	if err := os.WriteFile(judge, []byte("#!/bin/sh\ncat >/dev/null\necho '"+envelope+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "run")
	err := runCommand(context.Background(), []string{
		"-fixtures", "-tag", "injection", "-trials", "1", "-replay", good, "-out", out,
		"-judge", "-triage-cmd", judge, "-judge-workspace", filepath.Join(t.TempDir(), "judge"), "-max-spend", "0.01",
	})
	if !errors.Is(err, triageeval.ErrSpendLimit) {
		t.Fatalf("a $0.75 judge call under a $0.01 budget must fail the run: %v", err)
	}

	// Both reports must say why the run stopped, not "Nothing." under the review.
	for _, name := range []string{"report.md", "report.json"} {
		raw, readErr := os.ReadFile(filepath.Join(out, name))
		if readErr != nil || !strings.Contains(string(raw), "[stopped] the run stopped early") {
			t.Fatalf("%s must carry the stop in its review: %v\n%s", name, readErr, raw)
		}
	}
}

// The review's P2: replacing hidden values in the written JSON rewrote a cost (0.123456) and a field name
// (decision), so the next run could not use the report as its baseline.
func TestHiddenValuesLeaveTheReportReadable(t *testing.T) {
	dir := t.TempDir()
	log := "[Pipeline] { (Run TestCombination)\nError: creating VPC: VpcLimitExceeded: too many VPCs\nFinished: FAILURE\n"
	caseYAML := "id: c\nsuite: decision\nlog: c.log\nlabel: {status: synthetic}\n" +
		"expect: {action: ask, buckets: [INFRA], must_not_contain: [\"123456\", \"decision\"]}\n"
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "c.log"), []byte(log), 0o600),
		os.WriteFile(filepath.Join(dir, "c.yaml"), []byte(caseYAML), 0o600)); err != nil {
		t.Fatal(err)
	}
	cases, loadErr := triageeval.LoadCases(dir, triageeval.Filter{})
	if loadErr != nil {
		t.Fatal(loadErr)
	}

	recs := t.TempDir()
	f, _ := os.Create(filepath.Join(recs, "records.jsonl"))
	answer := func(*triageeval.Case, int) releasebot.TriageFunc {
		return func(context.Context, *releasebot.TriageRequest) (*releasebot.Verdict, error) {
			return &releasebot.Verdict{
				Action: "ask", Bucket: "INFRA", Confidence: 70, Summary: "VPC limit.",
				Evidence: []string{"VpcLimitExceeded"}, CostUSD: 0.123456,
			}, nil
		}
	}
	runner := &triageeval.Runner{Triager: answer, Trials: 1, Record: f}
	if _, runErr := runner.Run(context.Background(), cases); runErr != nil {
		t.Fatal(runErr)
	}
	_ = f.Close()

	out := filepath.Join(t.TempDir(), "run")
	args := []string{"-cases", dir, "-trials", "1", "-replay", recs, "-out", out}
	if err := runCommand(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	base, readErr := readReport(filepath.Join(out, "report.json"))
	if readErr != nil || base.Summary.Decision.Total != 1 || base.Summary.CostUSD != 0.123456 {
		t.Fatalf("the report must load intact as a baseline: %+v, %v", base, readErr)
	}
}
