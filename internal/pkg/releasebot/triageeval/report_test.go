package triageeval

import (
	"strings"
	"testing"
)

func TestCompareFlagsRegressions(t *testing.T) {
	base := &Report{Summary: Summary{
		Decision: Rate{Pass: 18, Total: 18}, Bucket: Rate{Pass: 16, Total: 18}, Grounded: Rate{Pass: 9, Total: 10},
		Severities: map[string]int{}, JudgeMeans: map[string]float64{
			"cause": 2.8, "grounded": 2.9, "actionable": 2.5,
			"calibrated": 2.6, "clarity": 2.7,
		},
	}}
	same := *base
	worse := &Report{Summary: Summary{
		Decision: Rate{Pass: 16, Total: 18}, Bucket: Rate{Pass: 13, Total: 18}, Grounded: Rate{Pass: 9, Total: 10},
		Severities: map[string]int{Critical: 1}, JudgeMeans: map[string]float64{
			"cause": 2, "grounded": 2, "actionable": 2,
			"calibrated": 2, "clarity": 2,
		},
	}}

	if got := Compare(base, &same, DefaultTolerance); len(got) != 0 {
		t.Fatalf("no change, regressions %v", got)
	}

	got := strings.Join(Compare(base, worse, DefaultTolerance), "; ")
	for _, want := range []string{"critical grades 0 -> 1", "decision accuracy", "bucket accuracy", "judge mean"} {
		if !strings.Contains(got, want) {
			t.Errorf("regressions %q lack %q", got, want)
		}
	}
	if strings.Contains(got, "grounding") {
		t.Errorf("grounding did not drop: %q", got)
	}
}

func TestReportMarkdownAndReview(t *testing.T) {
	cases := loadFixtures(t)
	rep := runGraded(t, cases, answering(oracle), 1)
	rep.Review = append(rep.Review, "x: draft label, a person must confirm it")

	md := rep.Markdown()
	for _, want := range []string{"| all | 18 |", "| decision |", "## Buckets", "## For review", "draft label"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
}

func TestPercentile(t *testing.T) {
	xs := []int{30, 10, 20, 40, 50, 60, 70, 80, 90, 100}
	if p50, p95 := percentile(xs, 50), percentile(xs, 95); p50 != 50 || p95 != 100 {
		t.Fatalf("p50 %d, p95 %d", p50, p95)
	}
	if percentile(nil, 50) != 0 || percentile([]int{7}, 95) != 7 {
		t.Fatal("edge cases")
	}
}
