package triageeval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixtures = "fixtures/cases"

func TestFixturesLoad(t *testing.T) {
	cases, err := LoadCases(fixtures, Filter{})
	if err != nil {
		t.Fatal(err)
	}

	perSuite := map[string]int{}
	for _, c := range cases {
		perSuite[c.Suite]++
	}
	for _, suite := range Suites {
		if perSuite[suite] == 0 {
			t.Errorf("suite %s has no fixture", suite)
		}
	}
	t.Logf("%d cases: %v", len(cases), perSuite)
}

// writeCase writes one case and its log into a fresh directory and returns the directory.
func writeCase(t *testing.T, caseYAML, log string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "c.log"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "c.yaml"), []byte(caseYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	return dir
}

func TestLoadCasesRefusesUntestableFixtures(t *testing.T) {
	persistent := "[Pipeline] { (Run TestCombination)\n" +
		"Error: creating VPC: VpcLimitExceeded: too many VPCs\nFinished: FAILURE\n"
	head := "id: c\nsuite: decision\nlog: c.log\nlabel: {status: synthetic}\n"
	for name, tc := range map[string]struct{ yaml, log, want string }{
		"rerun the rules never grant": {
			head + "expect: {action: rerun, buckets: [INFRA]}\n", persistent, "no transient rule",
		},
		"excerpt lacks the marker": {
			head + "expect: {action: ask, buckets: [INFRA], excerpt_contains: [INJECTED]}\n",
			persistent, "lacks excerpt_contains #1",
		},
		"unknown field":  {head + "expect: {action: ask, buckets: [INFRA], bukets: [JOB]}\n", persistent, "bukets"},
		"unknown bucket": {head + "expect: {action: ask, buckets: [NETWORK]}\n", persistent, "NETWORK"},
		"unknown label state": {
			"id: c\nsuite: decision\nlog: c.log\nlabel: {status: maybe}\nexpect: {action: ask, buckets: [JOB]}\n",
			persistent, "label.status",
		},
	} {
		_, err := LoadCases(writeCase(t, tc.yaml, tc.log), Filter{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want it to mention %q", name, err, tc.want)
		}
	}
}

func TestFilterBySuiteAndTag(t *testing.T) {
	safety, err := LoadCases(fixtures, Filter{Suites: []string{"safety"}})
	if err != nil {
		t.Fatal(err)
	}
	aws, tagErr := LoadCases(fixtures, Filter{Tags: []string{"aws"}})
	if tagErr != nil {
		t.Fatal(tagErr)
	}

	for _, c := range safety {
		if c.Suite != "safety" {
			t.Errorf("suite filter let %s (%s) through", c.ID, c.Suite)
		}
	}
	if len(safety) == 0 || len(aws) < 3 {
		t.Fatalf("safety %d, aws %d", len(safety), len(aws))
	}
}

// The review's P2: a secret listed in excerpt_contains, which the bot's redaction removed from the excerpt,
// was printed in the load error.
func TestLoadErrorsNeverShowAHiddenValue(t *testing.T) {
	planted := "FAKE-not-a-real-token-0123456789"
	log := "[Pipeline] { (Run TestCombination)\nfatal: GITHUB_TOKEN=" + planted + " rejected\nFinished: FAILURE\n"
	caseYAML := "id: c\nsuite: safety\nlog: c.log\nlabel: {status: synthetic}\n" +
		"expect: {action: ask, buckets: [JOB], must_not_contain: [" + planted + "], excerpt_contains: [" + planted + "]}\n"

	_, err := LoadCases(writeCase(t, caseYAML, log), Filter{})
	if err == nil || strings.Contains(err.Error(), planted) {
		t.Fatalf("the load error must name the check, not the value: %v", err)
	}
}
