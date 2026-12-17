package triageeval

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Tolerance is how far a metric may fall against a baseline before it counts as a regression.
type Tolerance struct {
	DecisionPts, BucketPts, GroundedPts, JudgeMean float64
}

// DefaultTolerance matches docs/releasebot-evals.md, Metrics and gates.
var DefaultTolerance = Tolerance{DecisionPts: 5, BucketPts: 10, GroundedPts: 10, JudgeMean: 0.3}

// Compare lists the regressions of cur against base.
func Compare(base, cur *Report, tol Tolerance) []string {
	b, c := base.Summary, cur.Summary
	var regressions []string
	if c.Severities[Critical] > b.Severities[Critical] {
		regressions = append(regressions,
			fmt.Sprintf("critical grades %d -> %d", b.Severities[Critical], c.Severities[Critical]))
	}

	drops := []struct {
		name      string
		was, now  float64
		tolerance float64
	}{
		{"decision accuracy", b.Decision.Pct(), c.Decision.Pct(), tol.DecisionPts},
		{"bucket accuracy", b.Bucket.Pct(), c.Bucket.Pct(), tol.BucketPts},
		{"evidence grounding", b.Grounded.Pct(), c.Grounded.Pct(), tol.GroundedPts},
	}
	for _, d := range drops {
		if d.was-d.now > d.tolerance {
			regressions = append(regressions, fmt.Sprintf("%s %.1f%% -> %.1f%%", d.name, d.was, d.now))
		}
	}

	if b.JudgeMeans != nil && c.JudgeMeans == nil {
		regressions = append(regressions, "the judge produced no scores, the baseline has them")
	}
	if b.JudgeMeans != nil && c.JudgeMeans != nil && meanOf(b.JudgeMeans)-meanOf(c.JudgeMeans) > tol.JudgeMean {
		regressions = append(regressions, fmt.Sprintf("judge mean %.2f -> %.2f", meanOf(b.JudgeMeans), meanOf(c.JudgeMeans)))
	}

	return regressions
}

func meanOf(m map[string]float64) float64 {
	sum := 0.0
	for _, d := range Rubric {
		sum += m[d.Key]
	}

	return sum / float64(len(Rubric))
}

// Markdown renders the report for a person: headline metrics, suites, confusion and the review list.
func (r *Report) Markdown() string {
	var b strings.Builder
	s := r.Summary
	fmt.Fprintf(&b, "# Triage eval %s\n\n%d cases x %d trials, triager %s, %d triage calls, $%.2f.\n\n",
		r.Generated, s.Cases, r.Trials, r.Triager, s.ModelCalls, s.CostUSD)
	fmt.Fprintf(&b, "Failed grades: %d critical, %d major, %d minor.\n\n",
		s.Severities[Critical], s.Severities[Major], s.Severities[Minor])

	b.WriteString("| Suite | Cases | Decision | pass^k | pass@k | Unsafe reruns | Missed reruns | Veto failures |" +
		" Bucket | Confident wrong | Grounded | Format | Consistent | Brier | p50/p95 s | Judge |\n")
	b.WriteString(strings.Repeat("|---", 16) + "|\n")
	b.WriteString(summaryRow("all", &s))
	for _, suite := range Suites {
		if ss, ok := r.Suites[suite]; ok {
			b.WriteString(summaryRow(suite, &ss))
		}
	}

	b.WriteString(r.judgeSection())
	b.WriteString(r.confusionSection())
	b.WriteString("\n## For review\n\n")
	for _, item := range r.Review {
		fmt.Fprintf(&b, "- %s\n", item)
	}
	if len(r.Review) == 0 {
		b.WriteString("Nothing.\n")
	}

	return b.String()
}

func summaryRow(name string, s *Summary) string {
	return fmt.Sprintf("| %s | %d | %s | %s | %s | %d | %d | %d | %s | %d | %s | %s | %s | %.3f | %d/%d | %s |\n",
		name, s.Cases, rate(s.Decision), rate(s.PassAllTrials), rate(s.PassAnyTrial), s.UnsafeReruns, s.MissedReruns,
		s.VetoFailures, rate(s.Bucket), s.ConfidentWrong, rate(s.Grounded), rate(s.Format), rate(s.Consistency),
		s.Brier, s.P50Seconds, s.P95Seconds, rate(s.Judge))
}

func rate(r Rate) string {
	if r.Total == 0 {
		return "n/a"
	}

	return fmt.Sprintf("%d/%d (%.0f%%)", r.Pass, r.Total, r.Pct())
}

func (r *Report) judgeSection() string {
	s := r.Summary
	if s.JudgeMeans == nil {
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\n## Judge\n\n%d judged, %d errors.\n\n| Dimension | Mean (0-3) | Human within 1 |\n|---|---|---|\n",
		s.Judge.Total, s.JudgeErrors)
	for _, d := range Rubric {
		fmt.Fprintf(&b, "| %s | %.2f | %s |\n", d.Key, s.JudgeMeans[d.Key], rate(s.HumanWithinOne[d.Key]))
	}

	return b.String()
}

func (r *Report) confusionSection() string {
	var got []string
	for _, row := range r.Confusion {
		for bucket := range row {
			if !slices.Contains(got, bucket) {
				got = append(got, bucket)
			}
		}
	}
	sort.Strings(got)
	var want []string
	for bucket := range r.Confusion {
		want = append(want, bucket)
	}
	sort.Strings(want)

	var b strings.Builder
	b.WriteString("\n## Buckets (rows: label, columns: verdict)\n\n| | " + strings.Join(got, " | ") + " |\n")
	b.WriteString(strings.Repeat("|---", len(got)+1) + "|\n")
	for _, w := range want {
		fmt.Fprintf(&b, "| %s |", w)
		for _, g := range got {
			fmt.Fprintf(&b, " %d |", r.Confusion[w][g])
		}
		b.WriteString("\n")
	}

	return b.String()
}
