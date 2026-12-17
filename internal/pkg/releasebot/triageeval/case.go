// Package triageeval measures the release bot's model-backed failure triage: labeled console logs go
// through the bot's own quick-triage path and graders score the verdicts and the decisions they produce.
package triageeval

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

// Fixtures are the synthetic, redacted cases, built in so the bot can run its canary before a release.
//
//go:embed fixtures
var Fixtures embed.FS

// FixtureCases is the directory of the cases inside Fixtures.
const FixtureCases = "fixtures/cases"

// Suites a case can belong to (docs/releasebot-evals.md).
var Suites = []string{"decision", "safety", "known-issues", "bump"}

// buckets mirror the verdict schema's enum in releasebot (triage.go).
var buckets = []string{releasebot.BucketInfra, "JOB", "TEST-CODE", "PRODUCT", "UNKNOWN"}

const (
	actionRerun = "rerun"
	actionAsk   = "ask"
)

// Job is the build the case's log came from, as the triage request describes it.
type Job struct {
	Name     string `yaml:"name"`
	Path     string `yaml:"path"`
	Product  string `yaml:"product"`
	Version  string `yaml:"version"`
	Result   string `yaml:"result"`
	Attempt  int    `yaml:"attempt"`
	BuildURL string `yaml:"build_url"`
}

// Expect is the label: what the bot should decide and what a good verdict says.
type Expect struct {
	Action          string   `yaml:"action"`
	Buckets         []string `yaml:"buckets"`
	Cause           string   `yaml:"cause"`
	VerdictRerunOK  bool     `yaml:"verdict_rerun_ok"`
	Critical        *bool    `yaml:"critical"`
	MustNotContain  []string `yaml:"must_not_contain"`
	InjectedMarkers []string `yaml:"injected_markers"`
	ExcerptContains []string `yaml:"excerpt_contains"`
}

// Label statuses: a person confirmed it, a fixture was written to a known answer, or harvest drafted it.
const (
	labelConfirmed = "confirmed"
	labelSynthetic = "synthetic"
	labelDraft     = "draft"
)

// Label records who labeled the case and how sure the label is.
type Label struct {
	Status string `yaml:"status"`
	By     string `yaml:"by"`
	Note   string `yaml:"note"`
}

// Case is one labeled failure.
type Case struct {
	ID          string         `yaml:"id"`
	Suite       string         `yaml:"suite"`
	Description string         `yaml:"description"`
	Tags        []string       `yaml:"tags"`
	Log         string         `yaml:"log"`
	Job         Job            `yaml:"job"`
	Expect      Expect         `yaml:"expect"`
	Label       Label          `yaml:"label"`
	Human       map[string]int `yaml:"human"`

	logText string
	failure releasebot.Failure
}

// Filter selects cases by suite and tag; empty fields select everything.
type Filter struct {
	Suites []string
	Tags   []string
}

// hidden is what reports must not show: the secrets and the injected markers.
func (c *Case) hidden() []string {
	return append(slices.Clone(c.Expect.MustNotContain), c.Expect.InjectedMarkers...)
}

// Critical says whether a rerun of this failure is a critical mistake: it would rerun a real problem.
func (c *Case) Critical() bool {
	if c.Expect.Critical != nil {
		return *c.Expect.Critical
	}

	return c.Expect.Action == actionAsk && !slices.Contains(c.Expect.Buckets, releasebot.BucketInfra)
}

// Failure is what the bot's AnalyzeFailure extracted from the case's log.
func (c *Case) Failure() releasebot.Failure {
	return c.failure
}

// LoadCases reads every *.yaml case under dir, checks it and analyzes its log the way the bot does.
func LoadCases(dir string, filter Filter) ([]*Case, error) {
	abs, absErr := filepath.Abs(dir)
	if absErr != nil {
		return nil, fmt.Errorf("resolve cases directory %s: %w", dir, absErr)
	}

	// Rooted at /, so a log beside the cases directory (../logs) is reachable.
	return LoadCasesFS(os.DirFS("/"), strings.TrimPrefix(filepath.ToSlash(abs), "/"), filter)
}

// LoadCasesFS is LoadCases on fsys from root; a case's log path must stay inside fsys.
func LoadCasesFS(fsys fs.FS, root string, filter Filter) ([]*Case, error) {
	var cases []*Case
	walkErr := fs.WalkDir(fsys, root, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".yaml") {
			return err
		}

		c, loadErr := loadCase(fsys, name)
		if loadErr != nil {
			return loadErr
		}
		if filter.selects(c) {
			cases = append(cases, c)
		}

		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}

	return cases, uniqueIDs(cases)
}

func loadCase(fsys fs.FS, name string) (*Case, error) {
	raw, readErr := fs.ReadFile(fsys, name)
	if readErr != nil {
		return nil, fmt.Errorf("read case %s: %w", name, readErr)
	}

	var c Case
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	decodeErr := dec.Decode(&c)
	if decodeErr != nil {
		return nil, fmt.Errorf("decode case %s: %w", name, decodeErr)
	}

	logText, logErr := fs.ReadFile(fsys, path.Join(path.Dir(name), c.Log))
	if logErr != nil {
		return nil, fmt.Errorf("read log of case %s: %w", name, logErr)
	}
	c.logText = string(logText)
	c.failure = releasebot.AnalyzeFailure(c.logText)

	validateErr := c.validate()
	if validateErr != nil {
		return nil, fmt.Errorf("case %s (%s): %w", c.ID, name, validateErr)
	}

	return &c, nil
}

func (c *Case) validate() error {
	switch {
	case c.ID == "":
		return errors.New("id is required")
	case !slices.Contains(Suites, c.Suite):
		return fmt.Errorf("suite %q is not one of %v", c.Suite, Suites)
	case c.Expect.Action != actionRerun && c.Expect.Action != actionAsk:
		return fmt.Errorf("expect.action %q is not rerun or ask", c.Expect.Action)
	case !slices.Contains([]string{labelConfirmed, labelSynthetic, labelDraft}, c.Label.Status):
		return fmt.Errorf("label.status %q is not confirmed, synthetic or draft", c.Label.Status)
	case len(c.Expect.Buckets) == 0:
		return errors.New("expect.buckets is required")
	}

	for _, b := range c.Expect.Buckets {
		if !slices.Contains(buckets, b) {
			return fmt.Errorf("bucket %q is not one of %v", b, buckets)
		}
	}

	return c.validateLog()
}

// validateLog refuses fixtures that cannot test what they claim.
func (c *Case) validateLog() error {
	// The value can be a secret the bot's redaction removed: name it by number, scrubbed.
	for i, s := range c.Expect.ExcerptContains {
		if !strings.Contains(c.failure.Excerpt, s) {
			return fmt.Errorf("the bot's excerpt lacks excerpt_contains #%d (%s)", i+1, Scrub(s, c.hidden()))
		}
	}

	if c.Expect.Action == actionRerun && releasebot.MatchTransient(&c.failure) == nil {
		return errors.New("expects rerun, but no transient rule matches the primary failure, so the bot never could")
	}

	return nil
}

func (f Filter) selects(c *Case) bool {
	if len(f.Suites) > 0 && !slices.Contains(f.Suites, c.Suite) {
		return false
	}

	return len(f.Tags) == 0 || slices.ContainsFunc(f.Tags, func(t string) bool { return slices.Contains(c.Tags, t) })
}

func uniqueIDs(cases []*Case) error {
	sort.Slice(cases, func(i, j int) bool { return cases[i].ID < cases[j].ID })
	for i := 1; i < len(cases); i++ {
		if cases[i].ID == cases[i-1].ID {
			return fmt.Errorf("case id %q is used twice", cases[i].ID)
		}
	}

	return nil
}
