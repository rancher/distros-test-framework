package qase

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"

	"github.com/onsi/ginkgo/v2"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"
)

const blockedStatus = "blocked"

// CaseSpecs maps a Qase case ID to the leaf texts of the specs that together make up that case.
type CaseSpecs map[int64][]string

// Without returns the cases that use none of specs, e.g. dropping the cases of a deselected workflow.
func (cs CaseSpecs) Without(specs ...string) CaseSpecs {
	drop := make(map[string]bool, len(specs))
	for _, s := range specs {
		drop[s] = true
	}
	kept := CaseSpecs{}
	for id, names := range cs {
		keep := true
		for _, n := range names {
			if drop[n] {
				keep = false
				break
			}
		}
		if keep {
			kept[id] = names
		}
	}

	return kept
}

// Minus removes specs from every case and drops the cases left empty, so a case that also covers
// deselected optional steps is still reported on the specs that ran.
func (cs CaseSpecs) Minus(specs ...string) CaseSpecs {
	drop := make(map[string]bool, len(specs))
	for _, s := range specs {
		drop[s] = true
	}
	kept := CaseSpecs{}
	for id, names := range cs {
		var rest []string
		for _, n := range names {
			if !drop[n] {
				rest = append(rest, n)
			}
		}
		if len(rest) > 0 {
			kept[id] = rest
		}
	}

	return kept
}

// ForTarget returns the cases one version's run receives. Specs in perTarget are renamed for the version;
// cases with none of them (e.g. the one-time Rancher install) are kept only when withShared is true.
func (cs CaseSpecs) ForTarget(perTarget map[string]bool, rename func(string) string, withShared bool) CaseSpecs {
	out := CaseSpecs{}
	for id, names := range cs {
		renamed, versioned := make([]string, len(names)), false
		for i, n := range names {
			renamed[i] = n
			if perTarget[n] {
				renamed[i], versioned = rename(n), true
			}
		}
		if versioned || withShared {
			out[id] = renamed
		}
	}

	return out
}

// SpecReportCaseResults reports one result per case into QASE_RUN_ID, for suites that cover several cases.
func (c Client) SpecReportCaseResults(
	ctx context.Context, cluster *driver.Cluster, report *ginkgo.Report, cases CaseSpecs, reportSummary string,
) error {
	runID, err := strconv.ParseInt(qaseRunID, 10, 32)
	if err != nil {
		return fmt.Errorf("invalid QASE_RUN_ID: %w", err)
	}

	return c.SpecReportCaseResultsToRun(ctx, cluster, report, cases, runID, reportSummary)
}

// SpecReportCaseResultsToRun reports one result per case into runID, e.g. one run per tested version.
func (c Client) SpecReportCaseResultsToRun(
	ctx context.Context, cluster *driver.Cluster, report *ginkgo.Report, cases CaseSpecs, runID int64, reportSummary string,
) error {
	if runID <= 0 || runID > math.MaxInt32 {
		return fmt.Errorf("invalid Qase run ID %d", runID)
	}
	tcs, _ := specReportToTestCase(report)
	var errs []error
	for _, req := range caseResults(cluster, tcs, cases, int32(runID), reportSummary) {
		resources.LogLevel("info", "Qase run %d case %d: %s", runID, *req.caseID, req.status)
		if cerr := c.createTestResult(ctx, &req); cerr != nil {
			errs = append(errs, fmt.Errorf("case %d: %w", *req.caseID, cerr))
		}
	}

	return errors.Join(errs...)
}

// caseResults builds one request per case: passed only when every spec of the case passed, failed when
// any failed, and blocked when none failed but some were skipped or never ran (a prerequisite failed).
func caseResults(
	cluster *driver.Cluster, tcs []TestCase, cases CaseSpecs, runID int32, reportSummary string,
) []createResultRequest {
	byName := make(map[string]TestCase, len(tcs))
	for _, tc := range tcs {
		byName[tc.Name] = tc
	}
	ids := make([]int64, 0, len(cases))
	for id := range cases {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	reqs := make([]createResultRequest, 0, len(ids))
	for _, id := range ids {
		var specs []TestCase
		var elapsed int64
		failed, complete := false, true
		for _, name := range cases[id] {
			tc, ok := byName[name]
			if !ok {
				tc = TestCase{Name: name, Status: "not run"}
			}
			specs = append(specs, tc)
			elapsed += tc.Elapsed
			switch tc.Status {
			case passStatus:
			case skipStatus, "pending", "not run":
				complete = false
			default: // failed, panicked, interrupted, timedout, aborted
				failed = true
			}
		}
		caseID := id
		req := createResultRequest{projectID: projectID, runID: runID, caseID: &caseID, time: newNullableInt64(elapsed)}
		parseResults(cluster, specs, reportSummary, &req)
		if !failed && !complete {
			req.status = blockedStatus
		}
		reqs = append(reqs, req)
	}

	return reqs
}
