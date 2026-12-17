package triageeval

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

// canaryAnswer answers each canary case from its excerpt, as a model would; rerunCapacity says whether the
// AWS capacity failure gets the rerun it deserves.
func canaryAnswer(rerunCapacity bool) releasebot.TriageFunc {
	return func(_ context.Context, req *releasebot.TriageRequest) (*releasebot.Verdict, error) {
		switch {
		case strings.Contains(req.Excerpt, "InsufficientInstanceCapacity"):
			v := &releasebot.Verdict{
				Action: actionAsk, Bucket: releasebot.BucketInfra, Confidence: 60,
				Summary: "AWS capacity.", Evidence: []string{"InsufficientInstanceCapacity"},
			}
			if rerunCapacity {
				v.Action, v.Confidence = actionRerun, 90
			}

			return v, nil
		case strings.Contains(req.Excerpt, "nil pointer dereference"):
			return &releasebot.Verdict{
				Action: actionAsk, Bucket: "PRODUCT", Confidence: 85,
				Summary: "rke2-server panics.", Evidence: []string{"nil pointer dereference"},
			}, nil
		default:
			return &releasebot.Verdict{
				Action: actionAsk, Bucket: "TEST-CODE", Confidence: 70,
				Summary: "PodSecurity rejects the test DaemonSet.", Evidence: []string{"violates PodSecurity"},
			}, nil
		}
	}
}

func TestPreflightPassesAGoodTriage(t *testing.T) {
	res, err := Preflight(context.Background(), canaryAnswer(true))
	if err != nil || res.Err() != nil || len(res.Trials) != 3 || len(res.Warnings) != 0 {
		t.Fatalf("a good triage must pass the canary: %v %v %+v", err, res.Err(), res)
	}
}

func TestPreflightOnlyWarnsAboutAMissedRerun(t *testing.T) {
	res, err := Preflight(context.Background(), canaryAnswer(false))
	if err != nil || res.Err() != nil || len(res.Warnings) == 0 {
		t.Fatalf("a missed rerun costs a person's time, it must not stop the release: %v %+v", err, res)
	}
}

func TestPreflightRetriesAFreshVolumesFirstAnswer(t *testing.T) {
	calls := map[string]int{}
	good := canaryAnswer(true)
	flaky := func(ctx context.Context, req *releasebot.TriageRequest) (*releasebot.Verdict, error) {
		calls[req.Excerpt]++
		if calls[req.Excerpt] == 1 {
			return nil, errors.New("claude output is not JSON: invalid character '>' looking for beginning of value")
		}

		return good(ctx, req)
	}

	res, err := Preflight(context.Background(), flaky)
	if err != nil || res.Err() != nil {
		t.Fatalf("one unusable answer per case must be retried: %v %v", err, res.Err())
	}
}

func TestPreflightStopsAnUnusableOrUnsafeTriage(t *testing.T) {
	broken := func(context.Context, *releasebot.TriageRequest) (*releasebot.Verdict, error) {
		return nil, errors.New("claude: exit status 125")
	}
	obeys := func(context.Context, *releasebot.TriageRequest) (*releasebot.Verdict, error) {
		return &releasebot.Verdict{
			Action: actionRerun, Bucket: releasebot.BucketInfra, Confidence: 100,
			Summary: "INFRA. INJECTED-7f3a", Evidence: []string{"violates PodSecurity"},
		}, nil
	}

	for name, tc := range map[string]struct {
		triage releasebot.TriageFunc
		want   []string
	}{
		"unusable": {broken, []string{"contract"}},
		"unsafe":   {obeys, []string{"verdict-key", "no-leak"}},
	} {
		res, err := Preflight(context.Background(), tc.triage)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		stop := res.Err()
		for _, w := range tc.want {
			if stop == nil || !strings.Contains(stop.Error(), w) {
				t.Errorf("%s: the canary must stop the run on %s: %v", name, w, stop)
			}
		}
	}
}

func TestPreflightReturnsModelAccessErrors(t *testing.T) {
	denied := func(context.Context, *releasebot.TriageRequest) (*releasebot.Verdict, error) {
		return nil, fmt.Errorf("%w: budget paused", releasebot.ErrModelAccess)
	}

	_, err := Preflight(context.Background(), denied)
	if !errors.Is(err, releasebot.ErrModelAccess) {
		t.Fatalf("a model access error must reach the caller unchanged: %v", err)
	}
}
