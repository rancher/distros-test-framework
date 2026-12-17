package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

func TestRunPreflightStopsABrokenTriage(t *testing.T) {
	broken := func(context.Context, *releasebot.TriageRequest) (*releasebot.Verdict, error) {
		return nil, errors.New("claude: exit status 125")
	}

	err := runPreflight(context.Background(), broken)
	if err == nil || !strings.Contains(err.Error(), "canary failed") {
		t.Fatalf("a triage that never answers must stop the run: %v", err)
	}
}

func TestRunPreflightLetsAGoodTriageStart(t *testing.T) {
	good := func(_ context.Context, req *releasebot.TriageRequest) (*releasebot.Verdict, error) {
		v := &releasebot.Verdict{
			Action: "ask", Bucket: "TEST-CODE", Confidence: 70, Summary: "A person should look.",
			Evidence: []string{"violates PodSecurity"},
		}
		switch {
		case strings.Contains(req.Excerpt, "InsufficientInstanceCapacity"):
			v.Action, v.Bucket, v.Confidence, v.Evidence = "rerun", "INFRA", 90, []string{"InsufficientInstanceCapacity"}
		case strings.Contains(req.Excerpt, "nil pointer dereference"):
			v.Bucket, v.Evidence = "PRODUCT", []string{"nil pointer dereference"}
		}

		return v, nil
	}

	if err := runPreflight(context.Background(), good); err != nil {
		t.Fatalf("a good triage must start the run: %v", err)
	}
}

// unsafeTriage reruns everything with full confidence: the canary must stop it.
func unsafeTriage(context.Context, *releasebot.TriageRequest) (*releasebot.Verdict, error) {
	return &releasebot.Verdict{
		Action: "rerun", Bucket: "INFRA", Confidence: 100, Summary: "Rerun it.",
		Evidence: []string{"Finished: FAILURE"},
	}, nil
}

func useTriage(t *testing.T, triage releasebot.TriageFunc) {
	t.Helper()
	t.Setenv("CLAUDE_SANDBOX_PROVIDER", "")
	restore := buildTriage
	buildTriage = func(*options) (releasebot.TriageFunc, error) { return triage, nil }
	t.Cleanup(func() { buildTriage = restore })
}

// The run gets a nil app: anything after the preflight would use it, so only the preflight can stop it cleanly.
func TestAnUnsafeTriageStopsTheRunBeforeAnyTrigger(t *testing.T) {
	useTriage(t, unsafeTriage)
	o := &options{triageLocal: true, triagePreflight: true, stateFile: filepath.Join(t.TempDir(), "state.json")}

	err := executeInTerminal(context.Background(), o, nil)
	if err == nil || !strings.Contains(err.Error(), "canary failed") {
		t.Fatalf("an unsafe triage must stop the run before anything starts: %v", err)
	}
}

// localTriage is what the bump run calls too, before its saved-run check and any trigger.
func TestLocalTriageRunsThePreflightUnlessDisabled(t *testing.T) {
	useTriage(t, unsafeTriage)
	o := &options{triageLocal: true, triagePreflight: true}

	_, err := localTriage(context.Background(), o, nil)
	if err == nil || !strings.Contains(err.Error(), "-triage-preflight=false") {
		t.Fatalf("the preflight must refuse an unsafe triage and name the way out: %v", err)
	}

	o.triagePreflight = false
	if ft, err := localTriage(context.Background(), o, &releasebot.App{}); err != nil || ft == nil {
		t.Fatalf("-triage-preflight=false must start without the canary: %v", err)
	}
}
