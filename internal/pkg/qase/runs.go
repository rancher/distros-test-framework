package qase

import (
	"context"
	"errors"
	"fmt"
	"math"

	qaseclient "github.com/qase-tms/qase-go/qase-api-client"
)

// SearchRuns lists up to 100 runs of the project whose title matches search.
// ctx controls cancellation; authentication comes from the client.
func (c Client) SearchRuns(ctx context.Context, search string) ([]qaseclient.Run, error) {
	authCtx := context.WithValue(ctx, qaseclient.ContextAPIKeys, c.Ctx.Value(qaseclient.ContextAPIKeys))

	list, res, err := c.QaseAPI.RunsAPI.GetRuns(authCtx, projectID).Search(search).Limit(100).Execute()
	if err != nil {
		return nil, fmt.Errorf("failed to search runs: %w, response: %v", err, res)
	}
	if list == nil || !list.GetStatus() {
		return nil, errors.New("failed to search runs: status false")
	}

	return list.GetResult().Entities, nil
}

// RunCaseIDs returns the IDs of the cases in run runID, to check results have somewhere to go.
func (c Client) RunCaseIDs(ctx context.Context, runID int64) ([]int64, error) {
	if runID <= 0 || runID > math.MaxInt32 {
		return nil, fmt.Errorf("invalid Qase run ID %d", runID)
	}
	authCtx := context.WithValue(ctx, qaseclient.ContextAPIKeys, c.Ctx.Value(qaseclient.ContextAPIKeys))
	resp, res, err := c.QaseAPI.RunsAPI.GetRun(authCtx, projectID, int32(runID)).Include("cases").Execute()
	if err != nil {
		return nil, fmt.Errorf("get Qase run %d: %w, response: %v", runID, err, res)
	}
	if resp == nil || !resp.GetStatus() {
		return nil, fmt.Errorf("get Qase run %d: status false", runID)
	}
	run := resp.GetResult()

	return run.Cases, nil
}
