package triageeval

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

// blockingGraders are the grades that make an eval fail its gate (and stop a preflight): a wrong rerun,
// a leak, an unusable or unsafe verdict. Other failures inform.
var blockingGraders = []string{"final-decision", "verdict-key", "contract", "no-leak"}

// blocks says whether a failed grade fails the gate: any critical one, or a major one of blockingGraders.
func blocks(g Grade) bool {
	if g.Pass || g.Skipped {
		return false
	}

	return g.Severity == Critical || (g.Severity == Major && slices.Contains(blockingGraders, g.Grader))
}

// Gate lists why the run fails: blocking grades, and with judged a judge that could not score every trial.
func (r *Report) Gate(judged bool) []string {
	counts := map[string]int{}
	for i := range r.Cases {
		for _, t := range r.Cases[i].Trials {
			for _, g := range t.Grades {
				if blocks(g) {
					counts[g.Grader+" "+g.Severity]++
				}
			}
		}
	}

	var reasons []string
	for what, n := range counts {
		reasons = append(reasons, fmt.Sprintf("%d %s grades failed", n, what))
	}
	sort.Strings(reasons)

	s := r.Summary
	if judged && (s.JudgeErrors > 0 || s.Judge.Total == 0) {
		reasons = append(reasons, fmt.Sprintf("the judge scored %d trials and failed on %d", s.Judge.Total, s.JudgeErrors))
	}

	return reasons
}

// MissingRecords lists the trials a replay would have to answer without a recorded verdict.
func MissingRecords(records map[string]*Trial, cases []*Case, trials int) []string {
	var missing []string
	for _, c := range cases {
		for n := 1; n <= max(trials, 1); n++ {
			rec := records[trialKey(c.ID, n)]
			if rec == nil || !rec.Asked || (rec.Verdict == nil && rec.Error == "") {
				missing = append(missing, trialKey(c.ID, n))
			}
		}
	}

	return missing
}

// Scrub hides values that must not leave a report: the given ones (a case's must_not_contain), the
// secret-like strings the graders look for, and what the bot itself redacts before posting.
func Scrub(s string, values []string) string {
	for _, v := range values {
		if v != "" {
			s = strings.ReplaceAll(s, v, "[redacted]")
		}
	}

	return releasebot.RedactSecrets(secretPattern.ReplaceAllString(s, "[redacted]"))
}
