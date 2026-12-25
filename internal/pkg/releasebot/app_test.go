package releasebot

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	qaseclient "github.com/qase-tms/qase-go/qase-api-client"

	"github.com/rancher/distros-test-framework/internal/pkg/qase"
)

// Jobs that use {{QASE_RUN_ID}} need the Qase client; without a token the CLI must stop before
// dispatching any workflow, so nothing is half-started.
func TestExecuteChecksQaseBeforeDispatch(t *testing.T) {
	t.Setenv("QASE_AUTOMATION_TOKEN", "")

	dispatches := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dispatches++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}

	plan := &Plan{
		RequestID: "rb-1",
		Workflows: []workflowDispatch{{Repo: "o/r", Workflow: "wf.yaml", Ref: "main"}},
		Jobs: []JenkinsJob{{
			Name: "smoke", Product: "rke2", Version: "v1.37.1-rc1+rke2r1", Controller: "mower", Path: "p",
			Params: map[string]string{"QASE_RUN_ID": "{{QASE_RUN_ID}}"},
		}},
	}
	p := &prepared{Plan: plan, Matrix: &Matrix{}, GitHub: gh}

	err := New(&Config{Poll: time.Millisecond, QaseTimeout: time.Second}).Execute(context.Background(), p, nil)
	if err == nil || !strings.Contains(err.Error(), "QASE_AUTOMATION_TOKEN") {
		t.Fatalf("expected a Qase token error, got %v", err)
	}
	if dispatches != 0 {
		t.Fatalf("%d workflow dispatches happened before the Qase check", dispatches)
	}

	// Without jobs that need a run id (-skip-jobs), no token is required and workflows dispatch.
	skipJobs := New(&Config{Poll: time.Millisecond, QaseTimeout: time.Second, SkipJobs: true})
	if err = skipJobs.Execute(context.Background(), p, nil); err != nil || dispatches != 1 {
		t.Fatalf("skip-jobs: err=%v dispatches=%d", err, dispatches)
	}
}

// fakeDispatches answers each workflow dispatch with the next status, calling onDispatch first.
func fakeDispatches(t *testing.T, statuses []int, onDispatch func()) (gh *gitHub, dispatches *int) {
	t.Helper()
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		status := statuses[n]
		n++
		onDispatch()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)

	return &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}, &n
}

// After the first dispatch may have started a workflow, any failure is a partial run; only a
// first dispatch rejected (4xx) or never sent (no token), or a failure before it, proves nothing started.
func TestExecuteMarksPartialRuns(t *testing.T) {
	wfs := []workflowDispatch{
		{Repo: "o/r", Workflow: "a.yaml", Ref: "qa-infra-RC-1"},
		{Repo: "o/r", Workflow: "b.yaml", Ref: "qa-infra-RC-1"},
	}
	jobs := []JenkinsJob{{Name: "smoke", Controller: "mower", Path: "p"}}
	matrix := &Matrix{Controller: map[string]Limits{"mower": {URL: "http://jenkins"}}}

	cases := []struct {
		name string
		// per dispatch
		statuses []int
		// cancel ctx once the first dispatch is accepted
		cancel     bool
		jobs       bool
		noToken    bool
		partial    bool
		dispatches int
	}{
		{name: "first dispatch rejected", statuses: []int{422}, partial: false, dispatches: 1},
		{name: "first dispatch outcome unknown", statuses: []int{502}, partial: true, dispatches: 1},
		{name: "second dispatch rejected", statuses: []int{204, 422}, partial: true, dispatches: 2},
		{name: "canceled after first dispatch", statuses: []int{204, 204}, cancel: true, partial: true, dispatches: 1},
		{name: "jenkins credentials missing", jobs: true, partial: false, dispatches: 0},
		{name: "github token missing", noToken: true, partial: false, dispatches: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			onDispatch := func() {}
			if tc.cancel {
				onDispatch = cancel
			}
			gh, dispatches := fakeDispatches(t, tc.statuses, onDispatch)
			if tc.noToken {
				gh.Token = ""
			}

			plan := &Plan{RequestID: "rb-1", Workflows: wfs}
			if tc.jobs {
				plan.Jobs = jobs
			}
			app := New(&Config{Poll: time.Millisecond})
			err := app.Execute(ctx, &prepared{Plan: plan, Matrix: matrix, GitHub: gh}, nil)
			if err == nil {
				t.Fatal("expected an error")
			}
			if got := errors.Is(err, errPartialRun); got != tc.partial {
				t.Fatalf("partial = %v, want %v (err: %v)", got, tc.partial, err)
			}
			if *dispatches != tc.dispatches {
				t.Fatalf("dispatches = %d, want %d", *dispatches, tc.dispatches)
			}
		})
	}
}

// A resume looks the Qase runs up as the first attempt did (manual runs carry no request id); runs
// still missing after the timeout are a normal failure, and a stopped run skips the lookup.
func TestResumeQaseLookup(t *testing.T) {
	title := "RKE2 September 2026 Patch Validation for v1.37.1+rke2r1"
	// One fake for both: Qase answers with a run created by hand, jenkins refuses every trigger.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/job/") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":true,"result":{"entities":[{"id":901,"title":%q,"description":null}]}}`, title)
	}))
	defer srv.Close()
	matrixPath := filepath.Join(t.TempDir(), "m.yaml")
	matrix := "controllers:\n  mower: {url: " + srv.URL + ", maxConcurrent: 1}\njobs: []\n"
	if writeErr := os.WriteFile(matrixPath, []byte(matrix), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	cfg := qaseclient.NewConfiguration()
	cfg.Servers = qaseclient.ServerConfigurations{{URL: srv.URL + "/v1"}}
	qctx := context.WithValue(context.Background(), qaseclient.ContextAPIKeys,
		map[string]qaseclient.APIKey{"TokenAuth": {Key: "tok"}})

	asked := 0
	app := New(&Config{
		MatrixPath: matrixPath, Poll: time.Millisecond, QaseTimeout: 50 * time.Millisecond,
		NewQase: func() (*Qase, error) {
			asked++
			return newQaseFrom(&qase.Client{QaseAPI: qaseclient.NewAPIClient(cfg), Ctx: qctx}), nil
		},
		JenkinsAuth: func(string) (string, string, bool) { return "u", "t", true },
	})
	saved := func(manual, stopped bool) *Progress {
		job := JenkinsJob{
			Name: "smoke", Product: "rke2", Version: "v1.37.1-rc1+rke2r1", Controller: "mower", Path: "p",
			QaseTitle: title, Params: map[string]string{"QASE_RUN_ID": "{{QASE_RUN_ID}}"},
		}

		return &Progress{
			RequestID: "rb-1", Stage: StageDispatched, QaseTitles: []string{title}, QaseManualRuns: manual,
			Stopped: stopped, Jobs: pendingRecords([]JenkinsJob{job}),
		}
	}

	// Manual runs: the one without a request marker is found, and the run goes on to its jobs.
	err := app.Resume(context.Background(), saved(true, false), &hooks{})
	if asked != 1 || err == nil || errors.Is(err, errResumeFailed) || strings.Contains(err.Error(), "not found") {
		t.Fatalf("manual runs: asked=%d err=%v", asked, err)
	}

	// Dispatched runs: the marker is required; none within the timeout is a normal failure.
	err = app.Resume(context.Background(), saved(false, false), &hooks{})
	if asked != 2 || err == nil || errors.Is(err, errResumeFailed) || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("dispatched runs: asked=%d err=%v", asked, err)
	}

	// Stopped before any build: no lookup, the jobs are reported as stopped.
	err = app.Resume(context.Background(), saved(false, true), &hooks{})
	if asked != 2 || err == nil || errors.Is(err, errResumeFailed) || !strings.Contains(err.Error(), "did not succeed") {
		t.Fatalf("stopped run: asked=%d err=%v", asked, err)
	}
}

// A plan with a required job that cannot run is refused before anything is dispatched.
func TestExecuteRefusesUnrunnablePlan(t *testing.T) {
	dispatches := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dispatches++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	plan := &Plan{
		RequestID: "rb-1",
		Workflows: []workflowDispatch{{Repo: "o/r", Workflow: "wf.yaml", Ref: "qa-infra-RC-1"}},
		Jobs:      []JenkinsJob{{Name: "arm", Controller: "mower", Path: "p/arm"}},
		Blocked:   []SkippedJob{{Path: "p/tar", Version: "v1", Reason: "job has no parameter INSTALL_VERSION"}},
	}

	p := &prepared{Plan: plan, Matrix: &Matrix{}, GitHub: gh}
	err := New(&Config{Poll: time.Millisecond}).Execute(context.Background(), p, nil)
	if err == nil || !strings.Contains(err.Error(), "not running") || dispatches != 0 {
		t.Fatalf("err=%v dispatches=%d", err, dispatches)
	}
}

// The Slack summary has no DRY-RUN/EXECUTE label: the message around it says whether it started.
func TestPlanSummaryHasNoMode(t *testing.T) {
	sum := planSummary(&Plan{RequestID: "rb-1"})
	labeled := strings.Contains(sum, "DRY-RUN") || strings.Contains(sum, "EXECUTE")
	if labeled || !strings.Contains(sum, "Release plan, request rb-1") {
		t.Fatalf("summary: %q", sum)
	}
}

// With -skip-workflows or -skip-jobs the plan says what will not run: the workflows (and the Qase runs
// they create) or the jenkins jobs; without them it reads as before.
func TestPlanSaysWhatIsSkipped(t *testing.T) {
	p := &Plan{
		RequestID: "rb-1", Workflows: []workflowDispatch{{Repo: "o/r", Workflow: "a.yaml"}},
		QaseTitles: []string{"K3S title"}, Jobs: []JenkinsJob{{Name: "smoke", Phase: 1}},
	}
	plain := planSummary(p)
	p.SkipWorkflows, p.SkipJobs = true, true
	skip := planSummary(p)

	if strings.Contains(plain, "not ") || !strings.Contains(plain, "Qase runs the workflow creates") {
		t.Fatalf("plain plan:\n%s", plain)
	}
	for _, want := range []string{
		"gitHub workflows (1, not dispatched: -skip-workflows)", "Qase runs (not created with -skip-workflows",
		"jenkins jobs (1, not triggered: -skip-jobs)",
	} {
		if !strings.Contains(skip, want) {
			t.Fatalf("missing %q:\n%s", want, skip)
		}
	}
}

// flakyBuilder fails the "smoke" path and passes every other job; builds finish on the first poll.
type flakyBuilder struct{}

func (flakyBuilder) Trigger(_ context.Context, j *JenkinsJob) (string, error) {
	return "q/" + j.Path, nil
}

func (flakyBuilder) BuildFromQueue(_ context.Context, q string) (string, error) { return "b/" + q, nil }

func (flakyBuilder) Finished(_ context.Context, b string) (done bool, result string, err error) {
	if b == "b/q/smoke" {
		return true, "FAILURE", nil
	}

	return true, "SUCCESS", nil
}

// A job a person skips counts as passed in the run's result, so the run does not end as failed
// (which would block new plans).
func TestRunJobsSkippedIsNotAFailure(t *testing.T) {
	commands := make(chan Command, 1)
	h := &hooks{Notify: func(string, string, ...any) {}, Triage: askTriager, Commands: commands}
	h.Help = func(string) {
		reply := make(chan string, 1)
		commands <- Command{Action: CommandSkip, Job: "smoke", By: "U1", Reply: reply}
		<-reply
	}
	matrix := &Matrix{Controller: map[string]Limits{"mower": {URL: "u", MaxConcurrent: 2}}}
	jobs := []JenkinsJob{
		{Name: "smoke", Product: "rke2", Version: "v1", Controller: "mower", Path: "smoke", Phase: 1},
		{
			Name: "conf", Product: "rke2", Version: "v1", Controller: "mower", Path: "conf", Phase: 2,
			DependsOn: []string{"smoke"},
		},
	}
	builders := map[string]Builder{"mower": flakyBuilder{}}

	app := New(&Config{Poll: time.Millisecond})
	if err := app.runJobs(context.Background(), h, &Progress{}, matrix, builders, jobs, nil); err != nil {
		t.Fatalf("runJobs = %v, want nil after a skip", err)
	}
}

// A dispatch that never left the bot says so: nothing can have started, so the run is not partial.
func TestDispatchNotSent(t *testing.T) {
	w := workflowDispatch{Repo: "o/r", Workflow: "wf.yaml", Ref: "main"}
	if _, err := (&gitHub{Token: ""}).Dispatch(context.Background(), w); !errors.Is(err, errDispatchNotSent) {
		t.Fatalf("no token: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := newGitHub("tok").Dispatch(ctx, w); !errors.Is(err, errDispatchNotSent) {
		t.Fatalf("canceled: %v", err)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := srv.URL
	srv.Close()
	gh := &gitHub{BaseURL: addr, Token: "tok", HTTP: http.DefaultClient}
	if _, err := gh.Dispatch(context.Background(), w); !errors.Is(err, errDispatchNotSent) {
		t.Fatalf("connection refused: %v", err)
	}
}

// The jenkins jobs start only once the gate run (release-checks) succeeded: a run that fails starts
// none, also when a restarted bot resumes a run saved before the check ended.
func TestJobsWaitForTheGateRun(t *testing.T) {
	for _, conclusion := range []string{"success", "failure"} {
		t.Run(conclusion, func(t *testing.T) {
			srv, polls, triggers := gateServer(t, conclusion)
			gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}

			matrix := &Matrix{Controller: map[string]Limits{"mower": {URL: srv.URL, MaxConcurrent: 1}}}
			job := JenkinsJob{Name: "smoke", Product: "k3s", Version: "v1", Controller: "mower", Path: "p"}
			plan := &Plan{
				RequestID: "rb-1", Jobs: []JenkinsJob{job},
				Workflows: []workflowDispatch{{Repo: "o/r", Workflow: "release-checks.yaml", Ref: "m", Gate: true}},
			}
			app := New(&Config{
				Poll: time.Millisecond, NewGitHub: func(string) *gitHub { return gh },
				JenkinsAuth: func(string) (string, string, bool) { return "u", "t", true },
			})

			err := app.Execute(context.Background(), &prepared{Plan: plan, Matrix: matrix, GitHub: gh}, nil)
			stopped := err != nil && strings.Contains(err.Error(), "no jenkins job was started")
			if *polls != 2 || stopped != (conclusion == "failure") || (*triggers > 0) != (conclusion == "success") {
				t.Fatalf("execute: polls=%d triggers=%d err=%v", *polls, *triggers, err)
			}

			saved := &Progress{
				RequestID: "rb-1", Stage: StageDispatched, Jobs: pendingRecords(plan.Jobs),
				Gates: []GateRun{{Repo: "o/r", Workflow: "release-checks.yaml", ID: 7}},
			}
			*triggers = 0
			app.cfg.MatrixPath = filepath.Join(t.TempDir(), "m.yaml")
			matrixYAML := "controllers:\n  mower: {url: " + srv.URL + ", maxConcurrent: 1}\njobs: []\n"
			if writeErr := os.WriteFile(app.cfg.MatrixPath, []byte(matrixYAML), 0o600); writeErr != nil {
				t.Fatal(writeErr)
			}
			err = app.Resume(context.Background(), saved, &hooks{})
			stopped = err != nil && strings.Contains(err.Error(), "no jenkins job was started")
			if *polls != 4 || stopped != (conclusion == "failure") || (*triggers > 0) != (conclusion == "success") {
				t.Fatalf("resume: polls=%d triggers=%d err=%v", *polls, *triggers, err)
			}
		})
	}
}

// gateServer fakes gitHub, jenkins and Qase: run 7 completes with conclusion on every second read,
// and any other request counts as a jenkins or Qase call (refused).
func gateServer(t *testing.T, conclusion string) (srv *httptest.Server, polls, triggers *int) {
	t.Helper()
	polls, triggers = new(int), new(int)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/dispatches"):
			_, _ = w.Write([]byte(`{"workflow_run_id":7}`))
		case r.URL.Path == "/repos/o/r/actions/runs/7":
			*polls++
			status := "in_progress"
			if *polls%2 == 0 {
				status = "completed"
			}
			_, _ = fmt.Fprintf(w, `{"status":%q,"conclusion":%q,"html_url":"h"}`, status, conclusion)
		default:
			*triggers++
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	return srv, polls, triggers
}

// A stop during the wait for the gate run ends the run at once, as stopped, whatever the read answers
// (in progress or green): no Qase lookup and no jenkins job, also on resume.
func TestStopEndsTheGateWait(t *testing.T) {
	for _, tc := range []struct {
		name string
		// reads already answered: the fake completes the run on even reads
		before int
	}{{name: "in progress", before: 0}, {name: "green", before: 1}} {
		t.Run(tc.name, func(t *testing.T) {
			stop := make(chan struct{})
			close(stop)
			srv, polls, calls := gateServer(t, "success")
			app, p := stopTestApp(t, srv)

			var saved Progress
			*polls = tc.before
			h := &hooks{Stop: stop, Save: func(pr Progress) error { saved = pr; return nil }}
			err := app.Execute(context.Background(), p, h)
			if *polls != tc.before+1 || *calls != 0 || err == nil || !saved.Stopped {
				t.Fatalf("execute: polls=%d qase/jenkins=%d stopped=%v err=%v", *polls, *calls, saved.Stopped, err)
			}

			resumed := &Progress{
				RequestID: "rb-1", Stage: StageDispatched, Jobs: pendingRecords(p.Plan.Jobs),
				QaseTitles: []string{"t"}, Gates: []GateRun{{Repo: "o/r", Workflow: "release-checks.yaml", ID: 7}},
			}
			*polls = tc.before
			err = app.Resume(context.Background(), resumed, &hooks{Stop: stop})
			if *polls != tc.before+1 || *calls != 0 || err == nil || !resumed.Stopped {
				t.Fatalf("resume: polls=%d qase/jenkins=%d stopped=%v err=%v", *polls, *calls, resumed.Stopped, err)
			}
		})
	}
}

// stopTestApp points jenkins and Qase at srv (each request there counts as a call) and plans one job
// that needs a Qase run id behind the release-checks gate.
func stopTestApp(t *testing.T, srv *httptest.Server) (*App, *prepared) {
	t.Helper()
	app, gh := appAt(t, srv, time.Hour)
	job := JenkinsJob{
		Name: "smoke", Product: "k3s", Version: "v1", Controller: "mower", Path: "p", QaseTitle: "t",
		Params: map[string]string{"QASE_RUN_ID": "{{QASE_RUN_ID}}"},
	}
	plan := &Plan{
		RequestID: "rb-1", Jobs: []JenkinsJob{job}, QaseTitles: []string{"t"},
		Workflows: []workflowDispatch{{Repo: "o/r", Workflow: "release-checks.yaml", Ref: "m", Gate: true}},
	}
	matrix := &Matrix{Controller: map[string]Limits{"mower": {URL: srv.URL, MaxConcurrent: 1}}}

	return app, &prepared{Plan: plan, Matrix: matrix, GitHub: gh}
}

// appAt is an app whose GitHub, Qase and jenkins (mower, in a matrix file for resumes) are srv.
func appAt(t *testing.T, srv *httptest.Server, poll time.Duration) (*App, *gitHub) {
	t.Helper()
	gh := &gitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	matrixPath := filepath.Join(t.TempDir(), "m.yaml")
	matrixYAML := "controllers:\n  mower: {url: " + srv.URL + ", maxConcurrent: 1}\njobs: []\n"
	if writeErr := os.WriteFile(matrixPath, []byte(matrixYAML), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	qcfg := qaseclient.NewConfiguration()
	qcfg.Servers = qaseclient.ServerConfigurations{{URL: srv.URL + "/v1"}}
	qctx := context.WithValue(context.Background(), qaseclient.ContextAPIKeys,
		map[string]qaseclient.APIKey{"TokenAuth": {Key: "tok"}})

	return New(&Config{
		Poll: poll, MatrixPath: matrixPath, QaseTimeout: 50 * time.Millisecond,
		NewGitHub: func(string) *gitHub { return gh },
		NewQase: func() (*Qase, error) {
			return newQaseFrom(&qase.Client{QaseAPI: qaseclient.NewAPIClient(qcfg), Ctx: qctx}), nil
		},
		JenkinsAuth: func(string) (string, string, bool) { return "u", "t", true },
	}), gh
}

const (
	rke2Title = "RKE2 December 2026 Patch Validation for v1.37.4+rke2r1"
	k3sTitle  = "K3S December 2026 Patch Validation for v1.37.4+k3s1"
)

// Active runs with the exact titles (an rc1 run for an rc2 plan) fill QASE_RUN_ID with release-checks dispatched
// alone; runs for some titles stop it before any dispatch, else the workflow creates them. Ids are saved.
func TestExecuteUsesExistingQaseRuns(t *testing.T) {
	rke2, k3s := rke2Title, k3sTitle
	run := `{"id":%d,"title":%q,"status":0,"description":"Version: v1.37.4-rc1%s"}`
	others := fmt.Sprintf(`{"id":1210,"title":%[1]q,"status":2,"description":"Version: v1.37.4-rc1"},`+
		`{"id":1211,"title":%[1]q,"status":1,"description":"Version: v1.37.4-rc1"},`+
		`{"id":1212,"title":"%[1]s (copy)","status":0,"description":"Version: v1.37.4-rc1"}`, rke2)
	all := map[string]string{rke2: fmt.Sprintf(run, 1198, rke2, "") + "," + others, k3s: fmt.Sprintf(run, 1201, k3s, "")}
	for _, tc := range []struct {
		name, err  string
		runs       map[string]string
		artifact   map[string]int64
		dispatched []string
		ids        map[string]int64
		manual     bool
	}{
		{"all", "did not succeed", all, nil, []string{"release-checks.yaml"}, map[string]int64{rke2: 1198, k3s: 1201}, true},
		{"some", "nothing was dispatched", map[string]string{rke2: fmt.Sprintf(run, 1198, rke2, "")}, nil, nil, nil, false},
		{
			"created", "did not succeed",
			map[string]string{rke2: others},
			map[string]int64{rke2: 1300, k3s: 1301},
			[]string{"release-checks.yaml", qaseWorkflow},
			map[string]int64{rke2: 1300, k3s: 1301},
			false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, dispatched := qaseRunsServer(t, tc.runs, tc.artifact)
			app, p := existingRunsApp(t, srv, rke2, k3s)

			var saved Progress
			err := app.Execute(context.Background(), p, &hooks{Save: func(pr Progress) error { saved = pr; return nil }})
			if err == nil || !strings.Contains(err.Error(), tc.err) || !slices.Equal(*dispatched, tc.dispatched) {
				t.Fatalf("err=%v dispatched=%v", err, *dispatched)
			}
			want := "{{QASE_RUN_ID}}"
			if tc.ids != nil {
				want = strconv.FormatInt(tc.ids[rke2], 10)
			}
			if !maps.Equal(saved.QaseRunIDs, tc.ids) || saved.QaseManualRuns != tc.manual ||
				p.Plan.Jobs[0].Params["QASE_RUN_ID"] != want {
				t.Fatalf("saved %+v, job params %v", saved, p.Plan.Jobs[0].Params)
			}
		})
	}
}

// A resume gives its jobs the saved Qase run ids without a lookup.
func TestResumeUsesSavedQaseRunIDs(t *testing.T) {
	srv, _ := qaseRunsServer(t, nil, nil)
	app, p := existingRunsApp(t, srv, rke2Title, k3sTitle)
	app.cfg.NewQase = func() (*Qase, error) { return nil, errors.New("no Qase lookup on resume") }
	saved := &Progress{
		RequestID: "rb-1", Stage: StageDispatched, QaseRunIDs: map[string]int64{rke2Title: 1198, k3sTitle: 1201},
		Jobs: pendingRecords(p.Plan.Jobs),
	}
	err := app.Resume(context.Background(), saved, &hooks{})
	if err == nil || errors.Is(err, errResumeFailed) || saved.Jobs[0].Job.Params["QASE_RUN_ID"] != "1198" {
		t.Fatalf("resume: err=%v params %v", err, saved.Jobs[0].Job.Params)
	}
}

// No new runs become visible to search. A serialized workflow returns its selected IDs in its own artifact.
func qaseRunsServer(t *testing.T, runs map[string]string, selected map[string]int64) (
	srv *httptest.Server, dispatched *[]string,
) {
	t.Helper()
	dispatched = new([]string)
	archive := qaseTestArchive(t, selected)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/dispatches"):
			*dispatched = append(*dispatched, path.Base(path.Dir(r.URL.Path)))
			if path.Base(path.Dir(r.URL.Path)) == qaseWorkflow {
				_, _ = w.Write([]byte(`{"workflow_run_id":8}`))
				return
			}
			_, _ = w.Write([]byte(`{"workflow_run_id":7}`))
		case r.URL.Path == "/repos/o/r/actions/runs/8/artifacts":
			_, _ = w.Write([]byte(`{"artifacts":[{"name":"qase-run-ids","id":9}]}`))
		case r.URL.Path == "/repos/o/r/actions/artifacts/9/zip":
			_, _ = w.Write(archive)
		case r.URL.Path == "/repos/o/r/actions/runs/7" || r.URL.Path == "/repos/o/r/actions/runs/8":
			_, _ = w.Write([]byte(`{"status":"completed","conclusion":"success","html_url":"h"}`))
		case strings.HasPrefix(r.URL.Path, "/v1/run/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"status":true,"result":{"entities":[%s]}}`, runs[r.URL.Query().Get("search")])
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	return srv, dispatched
}

func qaseTestArchive(t *testing.T, ids map[string]int64) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("qase-run-ids.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.NewEncoder(f).Encode(ids); err != nil {
		t.Fatal(err)
	}
	if err = zw.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

// existingRunsApp plans release-checks, the Qase workflow and one job per title, for v1.37.4-rc2.
func existingRunsApp(t *testing.T, srv *httptest.Server, titles ...string) (*App, *prepared) {
	t.Helper()
	app, gh := appAt(t, srv, time.Millisecond)
	plan := &Plan{
		RequestID: "rb-1", QaseTitles: titles,
		Workflows: []workflowDispatch{
			{Repo: "o/r", Workflow: "release-checks.yaml", Ref: "m", Gate: true},
			{Repo: "o/r", Workflow: qaseWorkflow, Ref: "m", Gate: true},
		},
	}
	for i, title := range titles {
		plan.Jobs = append(plan.Jobs, JenkinsJob{
			Name: fmt.Sprintf("smoke%d", i), Product: "rke2", Version: "v1.37.4-rc2+rke2r1", Controller: "mower",
			Path: fmt.Sprintf("p%d", i), QaseTitle: title, Params: map[string]string{"QASE_RUN_ID": "{{QASE_RUN_ID}}"},
		})
	}
	matrix := &Matrix{Controller: map[string]Limits{"mower": {URL: srv.URL, MaxConcurrent: 1}}}

	return app, &prepared{Plan: plan, Matrix: matrix, GitHub: gh}
}

func TestQasePreflightBeforeWorkflowOnlyDispatch(t *testing.T) {
	runs := map[string]string{rke2Title: fmt.Sprintf(`{"id":78,"title":%q,"status":0}`, rke2Title)}
	srv, dispatches := qaseRunsServer(t, runs, nil)
	app, p := existingRunsApp(t, srv, rke2Title, k3sTitle)
	app.cfg.SkipJobs = true
	err := app.Execute(context.Background(), p, nil)
	if err == nil || !strings.Contains(err.Error(), "nothing was dispatched") || len(*dispatches) != 0 {
		t.Fatalf("partial workflow-only run: err=%v dispatches=%v", err, *dispatches)
	}
}

func TestQasePreflightTimesOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/run/") {
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	app, p := existingRunsApp(t, srv, rke2Title)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := app.Execute(ctx, p, nil)
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("preflight timeout: err=%v, caller=%v", err, ctx.Err())
	}
}

func TestQaseCheckpointAndResume(t *testing.T) {
	var lookups []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		title := r.URL.Query().Get("search")
		lookups = append(lookups, title)
		id := 31
		if title == k3sTitle {
			id = 32
		}
		w.Header().Set("Content-Type", "application/json")
		row := map[string]any{"id": id, "title": title}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": true, "result": map[string]any{"entities": []any{row}}})
	}))
	t.Cleanup(srv.Close)
	app, plan := existingRunsApp(t, srv, rke2Title, k3sTitle)
	progress := &Progress{QaseManualRuns: true, QaseTitles: plan.Plan.QaseTitles, Stage: StageDispatched}
	var disk Progress
	saveErr := errors.New("write failed")
	h := &hooks{Notify: app.cfg.Log, Save: func(p Progress) error {
		if len(p.QaseRunIDs) > 1 {
			return saveErr
		}
		disk = p.clone()

		return nil
	}}
	err := app.resolveQase(context.Background(), h, plan.GitHub, nil, progress, plan.Plan.Jobs)
	if !errors.Is(err, errResumeFailed) || !errors.Is(err, saveErr) ||
		disk.QaseRunIDs[rke2Title] != 31 || len(disk.QaseRunIDs) != 1 {
		t.Fatalf("checkpoint: err=%v, disk=%v", err, disk.QaseRunIDs)
	}
	if plan.Plan.Jobs[0].Params["QASE_RUN_ID"] != qaseRunPlaceholder {
		t.Fatal("used IDs before saving")
	}
	h.Save = nil
	err = app.resolveQase(context.Background(), h, plan.GitHub, nil, &disk, plan.Plan.Jobs)
	if err != nil || !slices.Equal(lookups, []string{rke2Title, k3sTitle, k3sTitle}) ||
		plan.Plan.Jobs[1].Params["QASE_RUN_ID"] != "32" {
		t.Fatalf("resume: err=%v, lookups=%v, params=%v", err, lookups, plan.Plan.Jobs[1].Params)
	}
}

func TestWorkflowQaseIDsMustMatchBeforeJobs(t *testing.T) {
	for _, ids := range []map[string]int64{{rke2Title: 0}, {k3sTitle: 9}, nil} {
		srv, _ := qaseRunsServer(t, nil, ids)
		app, p := existingRunsApp(t, srv, rke2Title)
		saved := &Progress{
			Stage: StageDispatched, QaseTitles: p.Plan.QaseTitles, Jobs: pendingRecords(p.Plan.Jobs),
			Gates: []GateRun{{Repo: "o/r", Workflow: qaseWorkflow, ID: 8}},
		}
		err := app.Resume(context.Background(), saved, &hooks{})
		if !errors.Is(err, errResumeFailed) || len(saved.QaseRunIDs) != 0 || saved.Stage != StageDispatched {
			t.Fatalf("artifact %v, state %v, err=%v", ids, saved, err)
		}
	}
}
