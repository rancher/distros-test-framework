package qase

import (
	"context"
	"fmt"
	"os"
	"strings"

	qaseclient "github.com/qase-tms/qase-go/qase-api-client"

	"github.com/rancher/distros-test-framework/internal/resources"
)

func (c Client) createRun(pd *processedTestdata, titleName, product, ciArch string) (*int64, error) {
	description, caseIDs := buildRun(pd)
	var runTitle string

	if ciArch == "arm64" {
		runTitle = titleName + " " + product + " ARM Docker test run - " + pd.testDate
	} else {
		runTitle = titleName + " " + product + " amd64 test run - " + pd.testDate
	}

	// specific case IDs instead of plan to ensure only filtered tests are included.
	createRunReq := c.QaseAPI.RunsAPI.CreateRun(c.Ctx, projectID).RunCreate(qaseclient.RunCreate{
		Title:           runTitle,
		Description:     newString(description),
		IncludeAllCases: newBool(false),
		Cases:           caseIDs,
		IsAutotest:      newBool(true),
	})

	res, httpRes, err := createRunReq.Execute()
	if err != nil {
		if httpRes != nil {
			return nil, fmt.Errorf("failed to create test run: %w, response: %v", err, httpRes.Body)
		}
		return nil, fmt.Errorf("failed to create test run: %w", err)
	}

	return res.Result.Id, nil
}

func buildRun(pd *processedTestdata) (desc string, caseIDs []int64) {
	suiteSummaries := buildSuiteSummaries(pd)
	caseIDs = collectCaseIDs(pd)

	description := fmt.Sprintf(
		"Total Test time: %s\nTest Date: %s\nFAILED: %d\nPASSED: %d\nSKIPPED: %d\n\n"+
			"Test Suite Summary:\n%s\nGH Actions: %s\n",
		pd.totalTestTime, pd.testDate, pd.failedTests, pd.passedTests, pd.skippedTests,
		strings.Join(suiteSummaries, "\n"), os.Getenv("COMMENT_LINK"),
	)

	return description, caseIDs
}

func buildSuiteSummaries(pd *processedTestdata) []string {
	var suiteSummaries []string
	for _, suite := range pd.testSuiteSummary {
		summary := fmt.Sprintf(
			"Suite: %s\n Elapsed time: %.2f min\n  Status: %s\n  Failed: %d, Passed: %d, Skipped: %d\n",
			suite.testSuiteName, suite.elapsedTime, suite.status,
			suite.failedTests, suite.passedTests, suite.skippedTests,
		)

		if suite.failedTests > 0 {
			if failedNames := getFailedTestNames(pd, suite.testSuiteName); failedNames != "" {
				summary += "  Failed Test Cases:\n" + failedNames
			}
		}
		suiteSummaries = append(suiteSummaries, summary)
	}

	return suiteSummaries
}

func getFailedTestNames(pd *processedTestdata, suiteName string) string {
	var failedTestNames string
	for _, overview := range pd.testSummary {
		if overview.testSuiteName == suiteName {
			for _, td := range overview.testCases {
				if strings.EqualFold(td.status, failStatus) {
					failedTestNames += fmt.Sprintf("    - %s\n", td.testCaseName)
				}
			}

			break
		}
	}

	return failedTestNames
}

func collectCaseIDs(pd *processedTestdata) []int64 {
	caseIDSet := make(map[int64]bool)
	var caseIDs []int64
	for _, overview := range pd.testSummary {
		for _, td := range overview.testCases {
			if td.caseID > 0 && !caseIDSet[td.caseID] {
				caseIDSet[td.caseID] = true
				caseIDs = append(caseIDs, td.caseID)
			}
		}
	}

	return caseIDs
}

// createTestResult receives the the createResultRequest and sends the request to create a test result in Qase.
func (c Client) createTestResult(ctx context.Context, req *createResultRequest) error {
	qaseRequest := qaseclient.ResultCreate{
		CaseId:  req.caseID,
		Status:  req.status,
		Time:    req.time,
		Comment: req.comment,
	}

	create := c.QaseAPI.ResultsAPI.CreateResult(ctx, req.projectID, req.runID).ResultCreate(qaseRequest)
	res, httpRes, err := create.Execute()
	if err != nil {
		return fmt.Errorf("failed to create test result: %w, response: %v", err, httpRes)
	}

	caseID := int64(0) // nil when the Qase IDs did not validate
	if req.caseID != nil {
		caseID = *req.caseID
	}
	resources.LogLevel("info", "Test result created: %t for project: %s run: %d case: %d",
		res.GetStatus(), req.projectID, req.runID, caseID)

	return nil
}

func (c Client) createBulkTestResult(reqs []createResultRequest) error {
	if len(reqs) == 0 {
		return nil
	}

	results := make([]qaseclient.ResultCreate, len(reqs))
	for i, r := range reqs {
		results[i] = qaseclient.ResultCreate{
			CaseId:  r.caseID,
			Status:  r.status,
			Comment: r.comment,
			Time:    r.time,
		}
	}

	bulkRequest := qaseclient.ResultcreateBulk{
		Results: results,
	}

	create := c.QaseAPI.ResultsAPI.CreateResultBulk(c.Ctx, projectID, reqs[0].runID)
	res, httpRes, err := create.ResultcreateBulk(bulkRequest).Execute()
	if err != nil {
		return fmt.Errorf("failed to create test result: %w, response: %v", err, httpRes)
	}

	resources.LogLevel("debug", "Test result created: %t, for project: %s, run: %d",
		res.GetStatus(), projectID, reqs[0].runID)

	return nil
}
