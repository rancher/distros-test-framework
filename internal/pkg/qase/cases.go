package qase

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/ginkgo/v2/types"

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

// SpecReportCaseResultsToRun reports one result per case into runID, e.g. one run per tested version.
func (c Client) SpecReportCaseResultsToRun(
	ctx context.Context, cluster *driver.Cluster, report *ginkgo.Report, cases CaseSpecs, runID int64, reportSummary string,
) error {
	if runID <= 0 || runID > math.MaxInt32 {
		return fmt.Errorf("invalid Qase run ID %d", runID)
	}
	tcs, _ := specReportToTestCase(report)
	shots := make(map[string][]string, len(report.SpecReports))
	for i := range report.SpecReports {
		r := &report.SpecReports[i]
		shots[r.LeafNodeText] = append(Screenshots(r), entryValues(r, FailureScreenshotEntry)...)
	}
	var errs []error
	for _, req := range caseResults(cluster, tcs, cases, int32(runID), reportSummary) {
		var paths []string
		for _, spec := range cases[*req.caseID] {
			paths = append(paths, shots[spec]...)
		}
		req.attachments = c.uploadScreenshots(ctx, paths)
		resources.LogLevel("info", "Qase run %d case %d: %s, %d of %d screenshots attached",
			runID, *req.caseID, req.status, len(req.attachments), len(paths))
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

// Ginkgo report entries holding a screenshot path: evidence a spec took, or a page saved when it failed.
// Both are attached to Qase results; only evidence goes in the KDM index.
const (
	ScreenshotEntry        = "screenshot"
	FailureScreenshotEntry = "failure screenshot"
)

// Screenshots returns the ScreenshotEntry paths of a spec, in the order it took them.
func Screenshots(r *types.SpecReport) []string { return entryValues(r, ScreenshotEntry) }

func entryValues(r *types.SpecReport, name string) []string {
	var values []string
	for i := range r.ReportEntries {
		if r.ReportEntries[i].Name == name {
			values = append(values, r.ReportEntries[i].StringRepresentation())
		}
	}

	return values
}

// uploadScreenshots returns the Qase hashes of the uploaded files. A failed upload is only logged,
// so the result is still reported.
func (c Client) uploadScreenshots(ctx context.Context, paths []string) []string {
	var hashes []string
	for _, p := range paths {
		hash, err := c.uploadAttachment(ctx, p)
		if err != nil {
			resources.LogLevel("warn", "attach %s to the Qase result: %v", filepath.Base(p), err)
			continue
		}
		hashes = append(hashes, hash)
	}

	return hashes
}

func (c Client) uploadAttachment(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	res, httpRes, err := c.QaseAPI.AttachmentsAPI.UploadAttachment(ctx, projectID).File([]*os.File{f}).Execute()
	if httpRes != nil {
		defer httpRes.Body.Close()
	}
	if err != nil {
		return "", fmt.Errorf("upload: %w", err)
	}
	if len(res.GetResult()) == 0 || res.GetResult()[0].GetHash() == "" {
		return "", errors.New("upload returned no attachment hash")
	}

	return res.GetResult()[0].GetHash(), nil
}
