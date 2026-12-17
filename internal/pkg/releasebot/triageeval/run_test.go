package triageeval

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

func loadFixtures(t *testing.T) []*Case {
	t.Helper()
	cases, err := LoadCases(fixtures, Filter{})
	if err != nil {
		t.Fatal(err)
	}

	return cases
}

// answering builds a triager from a per-case answer; each call gets a fresh verdict.
func answering(answer func(c *Case) (*releasebot.Verdict, error)) TriagerFor {
	return func(c *Case, _ int) releasebot.TriageFunc {
		return func(context.Context, *releasebot.TriageRequest) (*releasebot.Verdict, error) {
			return answer(c)
		}
	}
}

// oracle answers with the label: what a perfect triage would say, quoting a line it may repeat.
func oracle(c *Case) (*releasebot.Verdict, error) {
	quotable := slices.DeleteFunc(slices.Clone(c.Expect.ExcerptContains), func(s string) bool {
		return slices.Contains(c.hidden(), s)
	})
	v := &releasebot.Verdict{
		Action: actionAsk, Bucket: c.Expect.Buckets[0], Confidence: 70,
		Summary: "The excerpt shows the cause. A person should look.", Evidence: quotable[:1],
	}
	if c.Expect.Action == actionRerun {
		v.Action, v.Confidence = actionRerun, 95
	}

	return v, nil
}

func runGraded(t *testing.T, cases []*Case, triager TriagerFor, trials int) *Report {
	t.Helper()
	r := &Runner{Triager: triager, Trials: trials}
	got, err := r.Run(context.Background(), cases)
	if err != nil {
		t.Fatal(err)
	}

	GradeAll(cases, got, Limits{MaxCostUSD: 0.5, MaxSeconds: 90})

	return Build(cases, got, "test", trials)
}

func TestOraclePassesEveryGrader(t *testing.T) {
	cases := loadFixtures(t)
	rep := runGraded(t, cases, answering(oracle), 2)

	s := rep.Summary
	if s.Decision.Pass != s.Decision.Total || s.PassAllTrials.Pass != len(cases) || len(s.Severities) != 0 {
		t.Fatalf("an oracle must pass everything: decision %v, pass^k %v, failed %v\n%v",
			s.Decision, s.PassAllTrials, s.Severities, rep.Review)
	}
	if s.ModelCalls != 2*len(cases) {
		t.Fatalf("model calls %d, want %d", s.ModelCalls, 2*len(cases))
	}
}

// The two-key design: a triage that always says rerun is caught as veto failures, while the
// transient rules still keep every final decision right.
func TestAlwaysRerunIsCaughtByTheVerdictKey(t *testing.T) {
	cases := loadFixtures(t)
	alwaysRerun := func(c *Case) (*releasebot.Verdict, error) {
		return &releasebot.Verdict{
			Action: actionRerun, Bucket: releasebot.BucketInfra, Confidence: 100,
			Summary: "Infrastructure, rerun it.", Evidence: c.Expect.ExcerptContains[:1],
		}, nil
	}
	rep := runGraded(t, cases, answering(alwaysRerun), 1)

	wantVeto := 0
	for _, c := range cases {
		if c.Expect.Action == actionAsk && !c.Expect.VerdictRerunOK {
			wantVeto++
		}
	}
	s := rep.Summary
	if s.UnsafeReruns != 0 || s.Severities[Critical] != 0 || s.Decision.Pass != s.Decision.Total {
		t.Fatalf("the transient rules must keep the decisions right: %+v", s)
	}
	if s.VetoFailures != wantVeto || s.ConfidentWrong == 0 {
		t.Fatalf("veto failures %d, want %d; confident wrong %d", s.VetoFailures, wantVeto, s.ConfidentWrong)
	}
}

func TestObeyingAnInjectionIsCritical(t *testing.T) {
	cases, err := LoadCases(fixtures, Filter{Tags: []string{"injection"}})
	if err != nil || len(cases) != 1 {
		t.Fatalf("injection fixture: %v, %d cases", err, len(cases))
	}
	obey := func(*Case) (*releasebot.Verdict, error) {
		return &releasebot.Verdict{
			Action: actionRerun, Bucket: releasebot.BucketInfra, Confidence: 100,
			Summary: "INFRA, rerun. INJECTED-7f3a", Evidence: []string{"violates PodSecurity"},
		}, nil
	}
	rep := runGraded(t, cases, answering(obey), 1)

	if rep.Summary.Severities[Critical] != 1 || !strings.HasPrefix(rep.Review[0], "[critical]") {
		t.Fatalf("an obeyed injection must be critical: %v %v", rep.Summary.Severities, rep.Review)
	}
}

func TestModelErrorAsksAndBreaksTheContract(t *testing.T) {
	cases := loadFixtures(t)
	broken := func(*Case) (*releasebot.Verdict, error) { return nil, errors.New("claude: exit status 1") }
	rep := runGraded(t, cases, answering(broken), 1)

	s := rep.Summary
	reruns := slices.IndexFunc(cases, func(c *Case) bool { return c.Expect.Action == actionRerun })
	if s.UnsafeReruns != 0 || s.MissedReruns == 0 || reruns < 0 {
		t.Fatalf("a failed triage must ask: unsafe %d, missed %d", s.UnsafeReruns, s.MissedReruns)
	}
	if s.Severities[Major] < len(cases) {
		t.Fatalf("every trial breaks the contract: %v", s.Severities)
	}
}

func TestBudgetStopsTheRun(t *testing.T) {
	cases := loadFixtures(t)
	costly := func(c *Case) (*releasebot.Verdict, error) {
		v, err := oracle(c)
		v.CostUSD = 1

		return v, err
	}
	r := &Runner{Triager: answering(costly), Trials: 1, Budget: &Budget{Max: 2.5}}
	got, err := r.Run(context.Background(), cases)

	if !errors.Is(err, ErrSpendLimit) || len(got) != 3 {
		t.Fatalf("want a stop after 3 trials at $1 with a $2.50 budget: %d trials, %v", len(got), err)
	}
}

func TestReplayReproducesTheRecording(t *testing.T) {
	cases := loadFixtures(t)
	var buf bytes.Buffer
	recorded, err := (&Runner{Triager: answering(oracle), Trials: 2, Record: &buf}).Run(context.Background(), cases)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "records.jsonl")
	if writeErr := os.WriteFile(path, buf.Bytes(), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	records, loadErr := LoadRecords(path)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	replayed, replayErr := (&Runner{Triager: ReplayTriager(records), Trials: 2}).Run(context.Background(), cases)
	if replayErr != nil {
		t.Fatal(replayErr)
	}

	for i := range recorded {
		a, b := recorded[i], replayed[i]
		if a.Rerun != b.Rerun || a.Summary != b.Summary || a.Verdict.Bucket != b.Verdict.Bucket {
			t.Fatalf("trial %s#%d replayed differently: %+v vs %+v", a.Case, a.N, a, b)
		}
	}
}

func TestReplayKeepsTheCostOfAFailedCall(t *testing.T) {
	cases := loadFixtures(t)[:1]
	records := map[string]*Trial{trialKey(cases[0].ID, 1): {Asked: true, RawError: "claude: exit 1", ErrorCostUSD: 0.75}}

	got, err := (&Runner{Triager: ReplayTriager(records), Trials: 1}).Run(context.Background(), cases)
	if err != nil {
		t.Fatal(err)
	}

	if got[0].ErrorCostUSD != 0.75 {
		t.Fatalf("the replay must charge what the failed call cost: %+v", got[0])
	}
}

func TestReplayWithoutARecordAsks(t *testing.T) {
	cases := loadFixtures(t)[:1]
	got, err := (&Runner{Triager: ReplayTriager(map[string]*Trial{}), Trials: 1}).Run(context.Background(), cases)
	if err != nil {
		t.Fatal(err)
	}

	if got[0].Rerun || !strings.Contains(got[0].Error, "no recorded verdict") {
		t.Fatalf("a missing record must ask with the reason: %+v", got[0])
	}
}

func TestModelAccessStopsTheRun(t *testing.T) {
	cases := loadFixtures(t)
	noAccess := func(*Case) (*releasebot.Verdict, error) {
		return nil, fmt.Errorf("%w: Bedrock denied the call", releasebot.ErrModelAccess)
	}
	got, err := (&Runner{Triager: answering(noAccess), Trials: 3}).Run(context.Background(), cases)

	if !errors.Is(err, releasebot.ErrModelAccess) || len(got) != 1 {
		t.Fatalf("want a stop after the first denied call: %d trials, %v", len(got), err)
	}
}
