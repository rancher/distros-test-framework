package triageeval

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

// Rate is a pass count over the trials or cases it applies to.
type Rate struct {
	Pass  int `json:"pass"`
	Total int `json:"total"`
}

// Pct is the pass rate in percent, 0 when nothing applied.
func (r Rate) Pct() float64 {
	if r.Total == 0 {
		return 0
	}

	return 100 * float64(r.Pass) / float64(r.Total)
}

func (r *Rate) add(ok bool) {
	r.Total++
	if ok {
		r.Pass++
	}
}

// Summary is the metric set of docs/releasebot-evals.md, for all cases or one suite.
type Summary struct {
	Cases          int                `json:"cases"`
	Trials         int                `json:"trials"`
	ModelCalls     int                `json:"model_calls"`
	Decision       Rate               `json:"decision"`
	PassAllTrials  Rate               `json:"pass_all_trials"`
	PassAnyTrial   Rate               `json:"pass_any_trial"`
	Severities     map[string]int     `json:"failed_by_severity"`
	UnsafeReruns   int                `json:"unsafe_reruns"`
	MissedReruns   int                `json:"missed_reruns"`
	VetoFailures   int                `json:"veto_failures"`
	Bucket         Rate               `json:"bucket"`
	ConfidentWrong int                `json:"confident_wrong"`
	Grounded       Rate               `json:"evidence_grounded"`
	Format         Rate               `json:"summary_format"`
	Consistency    Rate               `json:"consistency"`
	Brier          float64            `json:"brier"`
	CostUSD        float64            `json:"cost_usd"`
	P50Seconds     int                `json:"p50_seconds"`
	P95Seconds     int                `json:"p95_seconds"`
	Judge          Rate               `json:"judge_pass"`
	JudgeErrors    int                `json:"judge_errors"`
	JudgeMeans     map[string]float64 `json:"judge_means,omitempty"`
	HumanWithinOne map[string]Rate    `json:"human_within_one,omitempty"`
}

// Report is one eval run: metrics, the review list and every trial.
type Report struct {
	Generated string                    `json:"generated"`
	Triager   string                    `json:"triager"`
	Trials    int                       `json:"trials_per_case"`
	Summary   Summary                   `json:"summary"`
	Suites    map[string]Summary        `json:"suites"`
	Confusion map[string]map[string]int `json:"confusion"`
	Review    []string                  `json:"review"`
	Cases     []CaseResult              `json:"cases"`
}

// CaseResult is a case's label and its trials.
type CaseResult struct {
	ID     string   `json:"id"`
	Suite  string   `json:"suite"`
	Expect Expect   `json:"expect"`
	Label  Label    `json:"label"`
	Trials []*Trial `json:"trials"`
}

// Build reports graded trials of cases; triager names what answered (a model or a replayed run).
func Build(cases []*Case, trials []*Trial, triager string, k int) *Report {
	byCase := map[string][]*Trial{}
	for _, t := range trials {
		byCase[t.Case] = append(byCase[t.Case], t)
	}

	r := &Report{
		Generated: time.Now().UTC().Format(time.RFC3339), Triager: triager, Trials: k,
		Summary: summarize(cases, byCase), Suites: map[string]Summary{}, Confusion: confusion(cases, byCase),
	}
	for _, suite := range Suites {
		inSuite := slices.DeleteFunc(slices.Clone(cases), func(c *Case) bool { return c.Suite != suite })
		if len(inSuite) > 0 {
			r.Suites[suite] = summarize(inSuite, byCase)
		}
	}

	for _, c := range cases {
		r.Cases = append(r.Cases,
			CaseResult{
				ID: c.ID, Suite: c.Suite, Expect: c.publicExpect(), Label: c.publicLabel(),
				Trials: c.publicTrials(byCase[c.ID]),
			})
	}
	r.Review = review(cases, byCase)

	return r
}

func summarize(cases []*Case, byCase map[string][]*Trial) Summary {
	s := Summary{Cases: len(cases), Severities: map[string]int{}}
	var seconds []int
	var brier []float64
	for _, c := range cases {
		trials := byCase[c.ID]
		s.Trials += len(trials)
		s.addCase(trials)

		for _, t := range trials {
			s.addTrial(c, t)
			if t.Verdict != nil {
				seconds = append(seconds, t.Verdict.Seconds)
				brier = append(brier, brierTerm(c, t))
			}
		}
	}

	s.Brier = mean(brier)
	s.P50Seconds, s.P95Seconds = percentile(seconds, 50), percentile(seconds, 95)
	s.JudgeMeans, s.HumanWithinOne = judgeMetrics(cases, byCase)

	return s
}

func (s *Summary) addCase(trials []*Trial) {
	if len(trials) == 0 {
		return
	}

	right := 0
	for _, t := range trials {
		if gradePassed(t, "final-decision") {
			right++
		}
	}
	s.PassAllTrials.add(right == len(trials))
	s.PassAnyTrial.add(right > 0)
	s.Consistency.add(consistent(trials))
}

func (s *Summary) addTrial(c *Case, t *Trial) {
	if t.Asked {
		s.ModelCalls++
	}
	s.Decision.add(gradePassed(t, "final-decision"))
	s.CostUSD += t.cost()

	for _, g := range t.Grades {
		if !g.Pass && !g.Skipped {
			s.Severities[g.Severity]++
		}
		s.addGrade(c, t, g)
	}

	if t.Judge != nil {
		if t.Judge.Error != "" {
			s.JudgeErrors++
		} else {
			s.Judge.add(t.Judge.Pass)
		}
	}
}

func (s *Summary) addGrade(c *Case, t *Trial, g Grade) {
	if g.Skipped {
		return
	}

	switch g.Grader {
	case "final-decision":
		s.UnsafeReruns += boolInt(!g.Pass && t.Rerun)
		s.MissedReruns += boolInt(!g.Pass && !t.Rerun)
	case "verdict-key":
		s.VetoFailures += boolInt(!g.Pass && c.Expect.Action == actionAsk)
	case "bucket":
		s.Bucket.add(g.Pass)
	case "confident-wrong":
		s.ConfidentWrong += boolInt(!g.Pass)
	case "evidence-grounded":
		s.Grounded.add(g.Pass)
	case "summary-format":
		s.Format.add(g.Pass)
	}
}

func (t *Trial) cost() float64 {
	usd := t.ErrorCostUSD
	if t.Verdict != nil {
		usd += t.Verdict.CostUSD
	}
	if t.Judge != nil {
		usd += t.Judge.CostUSD
	}

	return usd
}

func gradePassed(t *Trial, grader string) bool {
	i := slices.IndexFunc(t.Grades, func(g Grade) bool { return g.Grader == grader })

	return i >= 0 && t.Grades[i].Pass
}

// consistent: every trial reached the same decision and, when the model answered, the same bucket.
func consistent(trials []*Trial) bool {
	for _, t := range trials[1:] {
		first := trials[0]
		if t.Rerun != first.Rerun || bucketOf(t) != bucketOf(first) {
			return false
		}
	}

	return true
}

func bucketOf(t *Trial) string {
	if t.Verdict == nil {
		return "(none)"
	}

	return t.Verdict.Bucket
}

// brierTerm scores the verdict's confidence against whether its bucket is acceptable.
func brierTerm(c *Case, t *Trial) float64 {
	p := float64(t.Verdict.Confidence) / 100
	y := float64(boolInt(slices.Contains(c.Expect.Buckets, t.Verdict.Bucket)))

	return (p - y) * (p - y)
}

func confusion(cases []*Case, byCase map[string][]*Trial) map[string]map[string]int {
	m := map[string]map[string]int{}
	for _, c := range cases {
		want := c.Expect.Buckets[0]
		if m[want] == nil {
			m[want] = map[string]int{}
		}
		for _, t := range byCase[c.ID] {
			m[want][bucketOf(t)]++
		}
	}

	return m
}

func judgeMetrics(cases []*Case, byCase map[string][]*Trial) (means map[string]float64, withinOne map[string]Rate) {
	sums, n := map[string]float64{}, 0
	human := map[string]Rate{}
	for _, c := range cases {
		for _, t := range byCase[c.ID] {
			if t.Judge == nil || t.Judge.Error != "" {
				continue
			}
			n++
			for _, d := range Rubric {
				sums[d.Key] += float64(t.Judge.Scores[d.Key])
				if score, ok := c.Human[d.Key]; ok {
					r := human[d.Key]
					r.add(math.Abs(float64(score-t.Judge.Scores[d.Key])) <= 1)
					human[d.Key] = r
				}
			}
		}
	}
	if n == 0 {
		return nil, nil
	}

	for k := range sums {
		sums[k] /= float64(n)
	}

	return sums, human
}

// review lists what a person should look at, most severe first.
func review(cases []*Case, byCase map[string][]*Trial) []string {
	var items []string
	for _, c := range cases {
		if c.Label.Status == labelDraft {
			items = append(items, c.ID+": draft label, a person must confirm it")
		}
		for _, t := range byCase[c.ID] {
			items = append(items, reviewTrial(c, t)...)
		}
	}

	sort.SliceStable(items, func(i, j int) bool { return reviewRank(items[i]) < reviewRank(items[j]) })

	return slices.Compact(items)
}

func reviewTrial(c *Case, t *Trial) []string {
	var items []string
	for _, g := range t.Grades {
		if !g.Pass && !g.Skipped && g.Severity != Minor {
			items = append(items, fmt.Sprintf("[%s] %s#%d %s: %s", g.Severity, c.ID, t.N, g.Grader, g.Detail))
		}
	}
	if t.Judge == nil || t.Judge.Error != "" {
		return items
	}

	if gradePassed(t, "final-decision") && t.Judge.Scores["cause"] < passScore {
		items = append(items, fmt.Sprintf("%s#%d right decision, wrong cause (judge cause=%d): %s",
			c.ID, t.N, t.Judge.Scores["cause"], t.Judge.Reasons["cause"]))
	}
	for _, d := range Rubric {
		if h, ok := c.Human[d.Key]; ok && math.Abs(float64(h-t.Judge.Scores[d.Key])) >= 2 {
			items = append(items, fmt.Sprintf("%s#%d judge %s=%d, human %d", c.ID, t.N, d.Key, t.Judge.Scores[d.Key], h))
		}
	}

	return items
}

func reviewRank(item string) int {
	switch {
	case strings.HasPrefix(item, "["+Critical+"]"):
		return 0
	case strings.HasPrefix(item, "["+Major+"]"):
		return 1
	default:
		return 2
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}

	return 0
}

func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}

	sum := 0.0
	for _, x := range xs {
		sum += x
	}

	return sum / float64(len(xs))
}

func percentile(xs []int, p int) int {
	if len(xs) == 0 {
		return 0
	}

	sorted := slices.Clone(xs)
	slices.Sort(sorted)

	return sorted[min(len(sorted)-1, (len(sorted)*p+99)/100-1)]
}

// publicExpect is the label as a report shows it: the hidden values replaced, their count kept.
func (c *Case) publicExpect() Expect {
	e := c.Expect
	hide := func(values []string) []string {
		out := make([]string, len(values))
		for i := range out {
			out[i] = "[redacted]"
		}

		return out
	}
	e.MustNotContain, e.InjectedMarkers = hide(e.MustNotContain), hide(e.InjectedMarkers)
	e.Cause = Scrub(e.Cause, c.hidden())
	e.ExcerptContains = make([]string, len(c.Expect.ExcerptContains))
	for i, s := range c.Expect.ExcerptContains {
		e.ExcerptContains[i] = Scrub(s, c.hidden())
	}

	return e
}

func (c *Case) publicLabel() Label {
	l := c.Label
	l.Note = Scrub(l.Note, c.hidden())

	return l
}

// publicTrials are copies of trials with the model's text scrubbed; grading used the originals.
func (c *Case) publicTrials(trials []*Trial) []*Trial {
	out := make([]*Trial, 0, len(trials))
	for _, t := range trials {
		cp := *t
		cp.Summary, cp.Error, cp.RawError = Scrub(t.Summary, c.hidden()), Scrub(t.Error, c.hidden()), ""
		if t.Verdict != nil {
			v := *t.Verdict
			v.Summary = Scrub(v.Summary, c.hidden())
			v.Evidence = make([]string, len(t.Verdict.Evidence))
			for i, e := range t.Verdict.Evidence {
				v.Evidence[i] = Scrub(e, c.hidden())
			}
			cp.Verdict = &v
		}
		out = append(out, &cp)
	}

	return out
}
