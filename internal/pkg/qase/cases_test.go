package qase

import (
	"reflect"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

func TestCaseResults(t *testing.T) {
	tcs := []TestCase{
		{Name: "deploy", Status: passStatus, Elapsed: 10},
		{Name: "reboot", Status: passStatus, Elapsed: 5},
		{Name: "provision", Status: failStatus, StackTrace: Failures{Message: "timed out"}},
		{Name: "snapshot", Status: skipStatus},
		{Name: "import", Status: "timedout"},
	}
	cases := CaseSpecs{
		171: {"deploy", "reboot"},    // every step passed
		169: {"deploy", "provision"}, // one step failed
		176: {"deploy", "snapshot"},  // a prerequisite failed, so a step was skipped
		173: {"import"},              // Ginkgo states other than failed still fail the case
		195: {"deploy", "missing"},   // a step that never ran is not proof the case passed
	}
	want := map[int64]string{169: failStatus, 171: passStatus, 173: failStatus, 176: blockedStatus, 195: blockedStatus}

	reqs := caseResults(&driver.Cluster{}, tcs, cases, 42, "summary")
	if len(reqs) != len(want) {
		t.Fatalf("got %d results, want %d", len(reqs), len(want))
	}
	for i, req := range reqs {
		if i > 0 && *reqs[i-1].caseID > *req.caseID {
			t.Errorf("results not in case order: %d before %d", *reqs[i-1].caseID, *req.caseID)
		}
		if req.status != want[*req.caseID] || req.runID != 42 || req.projectID != projectID {
			t.Errorf("case %d: status %q run %d project %q; want %q", *req.caseID, req.status, req.runID,
				req.projectID, want[*req.caseID])
		}
	}
	got := reqs[0]
	if *got.caseID != 169 || got.comment.Get() == nil || !strings.Contains(*got.comment.Get(), "timed out") ||
		got.time.Get() == nil || *got.time.Get() != 10 {
		t.Errorf("case 169 must carry the failure and the summed time: %v, %v", got.comment.Get(), got.time.Get())
	}
}

func TestCaseSpecsMinus(t *testing.T) {
	cases := CaseSpecs{176: {"snapshot", "restore"}, 216: {"load", "provision", "snapshot", "restore"}, 171: {"deploy"}}
	got := cases.Minus("snapshot", "restore")
	want := CaseSpecs{216: {"load", "provision"}, 171: {"deploy"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Minus = %v, want %v", got, want)
	}
	if len(cases[216]) != 4 {
		t.Fatal("Minus must leave the original alone")
	}
}

func TestCaseSpecsWithout(t *testing.T) {
	cases := CaseSpecs{171: {"deploy", "reboot"}, 169: {"provision"}, 216: {"load", "provision", "snapshot"}}
	got := cases.Without("provision", "import")
	if len(got) != 1 || got[171] == nil {
		t.Fatalf("Without = %v, want only case 171", got)
	}
	if len(cases.Without()) != 3 || len(cases) != 3 {
		t.Fatal("Without must keep every case when nothing is dropped and leave the original alone")
	}
}
