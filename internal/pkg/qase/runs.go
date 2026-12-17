package qase

import (
	"context"
	"errors"
	"fmt"

	qaseclient "github.com/qase-tms/qase-go/qase-api-client"
)

// SearchRuns lists the runs of the project whose title matches search.
// ctx controls cancellation; authentication comes from the client.
func (c Client) SearchRuns(ctx context.Context, search string) ([]qaseclient.Run, error) {
	authCtx := context.WithValue(ctx, qaseclient.ContextAPIKeys, c.Ctx.Value(qaseclient.ContextAPIKeys))

	const pageSize = 100
	var runs []qaseclient.Run
	for offset := int32(0); ; offset += pageSize {
		list, _, err := c.QaseAPI.RunsAPI.GetRuns(authCtx, projectID).Search(search).Limit(pageSize).Offset(offset).Execute()
		if err != nil {
			return nil, fmt.Errorf("search Qase runs at offset %d: %w", offset, err)
		}
		if list == nil || !list.GetStatus() || !list.HasResult() {
			return nil, errors.New("failed to search runs: invalid Qase result")
		}
		page := list.GetResult().Entities
		if page == nil {
			return nil, errors.New("failed to search runs: missing Qase entities")
		}
		runs = append(runs, page...)
		if len(page) < pageSize {
			return runs, nil
		}
	}
}
