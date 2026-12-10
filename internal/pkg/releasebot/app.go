package releasebot

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

type logFunc func(level, format string, args ...any)

type Config struct {
	MatrixPath string
	DTFRef     string
	// the captain's; their HOSTNAME_PREFIX base (PrefixFromLogin)
	SUSELogin     string
	SkipTagCheck  bool
	SkipWorkflows bool
	SkipJobs      bool
	Poll          time.Duration
	QaseTimeout   time.Duration
	GitHubToken   string
	JenkinsAuth   func(controller string) (user, token string, ok bool)

	// ControllerURL overrides a controller's matrix URL when it returns non-empty (JENKINS_<NAME>_URL).
	ControllerURL func(controller string) string
	NewQase       func() (*Qase, error)
	NewGitHub     func(token string) *gitHub
	NewJenkins    func(baseURL, user, token string) *jenkins
	Log           logFunc
}

type App struct {
	cfg               Config
	controllerMu      sync.Mutex
	controllers       map[string]controllerClient
	controllersLoaded bool
}

func New(cfg *Config) *App {
	a := &App{cfg: *cfg}
	if a.cfg.Log == nil {
		a.cfg.Log = func(string, string, ...any) {}
	}
	if a.cfg.NewQase == nil {
		a.cfg.NewQase = newQase
	}
	if a.cfg.NewGitHub == nil {
		a.cfg.NewGitHub = newGitHub
	}
	if a.cfg.NewJenkins == nil {
		a.cfg.NewJenkins = NewJenkins
	}
	if a.cfg.JenkinsAuth == nil {
		a.cfg.JenkinsAuth = func(string) (string, string, bool) { return "", "", false }
	}
	if a.cfg.ControllerURL == nil {
		a.cfg.ControllerURL = func(string) string { return "" }
	}

	return a
}

// loadMatrix reads the matrix with the environment's overrides: the DTF ref and controller URLs.
func (a *App) loadMatrix() (*Matrix, error) {
	m, err := LoadMatrixWithRef(a.cfg.MatrixPath, a.cfg.DTFRef)
	if err != nil {
		return nil, err
	}
	// without one, Prepare refuses to plan
	m.PrefixBase, _ = PrefixFromLogin(a.cfg.SUSELogin)

	for name, lim := range m.Controller {
		override := a.cfg.ControllerURL(name)
		if override == "" {
			continue
		}

		// The URL is logged and receives the credentials: a plain https origin only.
		u, parseErr := url.Parse(override)
		if parseErr != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" {
			return nil, fmt.Errorf("JENKINS_%s_URL must be an https URL without credentials or query",
				strings.ToUpper(name))
		}

		lim.URL = override
		m.Controller[name] = lim
	}

	return m, nil
}

// hooks are one run's controls; listen mode sets them per run, the one-shot CLI leaves them empty.
type hooks struct {
	Notify    logFunc
	Stop      <-chan struct{}
	SetStatus func(func() string)
	Capacity  *Capacity
	Owner     string
	Commands  <-chan Command
	Help      func(string)
	Triage    Triager
	Deep      Triager

	// Save keeps the run's progress at each change, so a restarted bot can resume it; may be nil.
	// While it fails no job is triggered (a restart would not know about the build).
	Save func(Progress) error

	// Ready and Go hold a resumed run until every resumed run took its builds' slots back (see
	// Scheduler.Ready); both may be nil.
	Ready func()
	Go    <-chan struct{}

	// LimitFor sets a controller's limit before each trigger (Scheduler.LimitFor); may be nil.
	LimitFor func(controller string, configured, ours int) int
}

func (h *hooks) save(p *Progress) error {
	if h.Save == nil {
		return nil
	}

	return h.Save(*p)
}

func (h *hooks) ready() {
	if h.Ready != nil {
		h.Ready()
	}
}

type prepared struct {
	Plan        *Plan
	Matrix      *Matrix
	GitHub      *gitHub
	controllers map[string]*jenkins
}

func (a *App) Prepare(ctx context.Context, req Request) (*prepared, error) {
	if req.BalerUnclear {
		return nil, errBalerUnclear
	}

	matrix, err := a.loadMatrix()
	if err != nil {
		return nil, err
	}
	if _, prefixErr := PrefixFromLogin(a.cfg.SUSELogin); prefixErr != nil {
		return nil, prefixErr
	}

	gh := a.cfg.NewGitHub(a.cfg.GitHubToken)
	controllers := a.controllerClients(matrix)
	now := time.Now()
	plan, err := buildPlan(ctx, req, matrix, now, newRequestID(now),
		&planResolver{gh: gh, jenkins: controllers})
	if err != nil {
		return nil, err
	}

	if !a.cfg.SkipTagCheck {
		if tagErr := checkTags(ctx, gh, plan.Request); tagErr != nil {
			return nil, tagErr
		}
	}

	plan.SkipWorkflows, plan.SkipJobs = a.cfg.SkipWorkflows, a.cfg.SkipJobs

	return &prepared{Plan: plan, Matrix: matrix, GitHub: gh, controllers: controllers}, nil
}

// Execute dispatches the workflows, waits for the Qase runs and runs the jobs.
func (a *App) Execute(ctx context.Context, p *prepared, h *hooks) (err error) {
	if h == nil {
		h = &hooks{}
	}
	if h.Notify == nil {
		h.Notify = a.cfg.Log
	}
	qase, builders, err := a.preflight(p)
	if err != nil {
		return err
	}

	started := false
	defer func() {
		if err != nil && started && !errors.Is(err, errPartialRun) {
			err = fmt.Errorf("%w: %w", errPartialRun, err)
		}
	}()

	progress := &Progress{RequestID: p.Plan.RequestID, Stage: StageDispatching}
	if !a.cfg.SkipWorkflows {
		if started, err = a.dispatch(ctx, h, p, qase, progress); err != nil {
			return err
		}
	}

	// From here on the run can be resumed: nothing it did so far would be repeated.
	jobs := p.Plan.Jobs
	if a.cfg.SkipJobs {
		jobs = nil
	}
	progress.Stage, progress.QaseTitles = StageDispatched, p.Plan.QaseTitles
	progress.Jobs = pendingRecords(jobs)
	progress.QaseManualRuns = a.cfg.SkipWorkflows || len(progress.QaseRunIDs) > 0
	if saveErr := h.save(progress); saveErr != nil {
		return fmt.Errorf("%w: save state after dispatch: %w", errResumeFailed, saveErr)
	}

	if len(jobs) == 0 && !slices.ContainsFunc(progress.Gates, isQaseGate) {
		return nil
	}

	prepErr := a.beforeJobs(ctx, h, p.GitHub, qase, progress, jobs)
	if prepErr != nil && !errors.Is(prepErr, errGateStopped) {
		return prepErr
	}

	if len(jobs) == 0 {
		return nil
	}
	if progress.Stopped {
		return a.runJobs(ctx, h, progress, p.Matrix, builders, jobs, progress.Jobs)
	}

	started = true

	return a.runJobs(ctx, h, progress, p.Matrix, builders, jobs, nil)
}

// dispatch sends the plan's workflows; when Qase already has an active run for every title (the Qase
// workflow ran before this run), that workflow is left out and those runs fill {{QASE_RUN_ID}}.
func (a *App) dispatch(ctx context.Context, h *hooks, p *prepared, qase *Qase, progress *Progress) (bool, error) {
	workflows := p.Plan.Workflows
	if qase != nil && slices.ContainsFunc(workflows, isQaseWorkflow) {
		ids, existingErr := existingQaseRuns(ctx, qase, p.Plan.QaseTitles, a.cfg.QaseTimeout)
		if existingErr != nil {
			return false, existingErr
		}

		if len(ids) > 0 {
			workflows = slices.DeleteFunc(slices.Clone(workflows), isQaseWorkflow)
			progress.QaseRunIDs = ids
			for _, t := range p.Plan.QaseTitles {
				h.Notify("info", "Qase run %d already exists, %s is not dispatched: %s", ids[t], qaseWorkflow, t)
			}
		}
	}

	// Unsaved, a restart could not tell that workflows were dispatched: nothing is sent then.
	if saveErr := h.save(progress); saveErr != nil {
		return false, fmt.Errorf("could not save the run state before dispatching: %w", saveErr)
	}

	started, gates, dispatchErr := dispatchWorkflows(ctx, h.Notify, p.GitHub, workflows)
	progress.Gates = gates

	return started, dispatchErr
}

// beforeJobs waits for the gate runs, then fills the Qase run ids; a stop during the wait marks
// progress stopped and returns errGateStopped.
func (a *App) beforeJobs(ctx context.Context, h *hooks, gh *gitHub, q *Qase, p *Progress, jobs []JenkinsJob) error {
	if p.Stopped {
		return errGateStopped
	}

	gateErr := a.waitGates(ctx, h, gh, p.Gates)
	if errors.Is(gateErr, errGateStopped) {
		p.Stopped = true
		if saveErr := h.save(p); saveErr != nil {
			return fmt.Errorf("%w: save stopped run: %w", errResumeFailed, saveErr)
		}
	}
	if gateErr != nil {
		return gateErr
	}

	return a.resolveQase(ctx, h, gh, q, p, jobs)
}

// errResumeFailed means a saved run could not be set up again (missing credentials, an unreadable
// matrix, no Qase runs).
var errResumeFailed = errors.New("could not resume the run")

// resumeFailed holds the slots of the run's builds still on jenkins (until a later start resumes it).
func (*App) resumeFailed(saved *Progress, h *hooks, cause error) error {
	if saved.Stage == StageJobs && h.Capacity != nil {
		for i := range saved.Jobs {
			switch rec := &saved.Jobs[i]; rec.State {
			case jobQueued, jobRunning, jobTriggering, jobUnknown:
				h.Capacity.take(rec.Job.Controller)
				h.Capacity.abandon(rec.Job.Controller, h.Owner)
			}
		}
	}
	h.ready()

	return fmt.Errorf("%w: %w", errResumeFailed, cause)
}

// errNotResumable marks a saved run a restarted bot cannot carry on: it stopped before its
// workflows were all dispatched, so whether something started is unknown.
var errNotResumable = errors.New("run cannot be resumed")

// Resume carries on a run saved by Execute (see hooks.Save) after the bot restarted: Qase run ids
// are looked up again if they were not applied yet, and the jobs continue where they were.
func (a *App) Resume(ctx context.Context, saved *Progress, h *hooks) (err error) {
	if h.Notify == nil {
		h.Notify = a.cfg.Log
	}
	if !saved.Resumable() {
		h.ready()
		return fmt.Errorf("%w: it stopped while dispatching its workflows", errNotResumable)
	}
	if saved.Stage != StageJobs {
		// no build on jenkins yet: nothing to take back before the others go on
		h.ready()
	}

	defer func() {
		if err != nil && !errors.Is(err, errPartialRun) && !errors.Is(err, errResumeFailed) {
			err = fmt.Errorf("%w: %w", errPartialRun, err)
		}
	}()

	matrix, err := a.loadMatrix()
	if err != nil {
		return a.resumeFailed(saved, h, err)
	}

	jobs := make([]JenkinsJob, 0, len(saved.Jobs))
	for i := range saved.Jobs {
		jobs = append(jobs, saved.Jobs[i].Job)
	}

	builders, err := buildersFor(matrix, a.controllerClients(matrix), jobs)
	if err != nil {
		return a.resumeFailed(saved, h, err)
	}

	progress := saved
	if saved.Stage == StageDispatched {
		gh := a.cfg.NewGitHub(a.cfg.GitHubToken)
		prepErr := a.beforeJobs(ctx, h, gh, nil, saved, jobs)
		if prepErr != nil && !errors.Is(prepErr, errGateStopped) {
			return prepErr
		}

		return a.runJobs(ctx, h, progress, matrix, builders, jobs, pendingRecords(jobs))
	}

	return a.runJobs(ctx, h, progress, matrix, builders, jobs, saved.Jobs)
}

func pendingRecords(jobs []JenkinsJob) []JobRecord {
	recs := make([]JobRecord, 0, len(jobs))
	for i := range jobs {
		recs = append(recs, JobRecord{Job: jobs[i], State: jobPending})
	}

	return recs
}

func isQaseWorkflow(w workflowDispatch) bool { return w.Workflow == qaseWorkflow }

func isQaseGate(g GateRun) bool { return g.Workflow == qaseWorkflow }

// The workflow artifact contains the exact IDs it selected, even when another request created the runs.
func (a *App) resolveQase(ctx context.Context, h *hooks, gh *gitHub, q *Qase, p *Progress, jobs []JenkinsJob) error {
	if p.hasQaseRunIDs() {
		return applyQaseRunIDs(jobs, p.QaseRunIDs)
	}
	if index := slices.IndexFunc(p.Gates, isQaseGate); index >= 0 {
		ids, err := gh.qaseRunIDs(ctx, p.Gates[index], p.QaseTitles)
		if err != nil {
			return fmt.Errorf("%w: read Qase IDs from workflow run %d: %w", errResumeFailed, p.Gates[index].ID, err)
		}
		p.QaseRunIDs = ids
		if err := h.saveQaseIDs(p); err != nil {
			return err
		}
		for _, title := range p.QaseTitles {
			h.Notify("info", "Qase run %d: %s", ids[title], title)
		}
	} else if jobsNeedQaseRun(jobs) {
		if q == nil {
			var err error
			q, err = a.cfg.NewQase()
			if err != nil {
				return fmt.Errorf("%w: jobs use {{QASE_RUN_ID}}: %w", errResumeFailed, err)
			}
		}
		if err := a.lookupQaseIDs(ctx, h, q, p); err != nil {
			return err
		}
	}

	return applyQaseRunIDs(jobs, p.QaseRunIDs)
}

func (p *Progress) hasQaseRunIDs() bool {
	for _, title := range p.QaseTitles {
		if p.QaseRunIDs[title] <= 0 {
			return false
		}
	}

	return len(p.QaseRunIDs) > 0
}

func (h *hooks) saveQaseIDs(p *Progress) error {
	if err := h.save(p); err != nil {
		return fmt.Errorf("%w: save Qase run IDs: %w", errResumeFailed, err)
	}

	return nil
}

// Manual runs and state saved by earlier bots still resolve missing IDs through Qase.
func (a *App) lookupQaseIDs(ctx context.Context, h *hooks, q *Qase, p *Progress) error {
	requestID := p.RequestID
	if p.QaseManualRuns {
		requestID = ""
	}
	h.Notify("info", "waiting for the Qase runs of request %q", requestID)
	if p.QaseRunIDs == nil {
		p.QaseRunIDs = make(map[string]int64)
	}

	save := func(title string, id int64) error {
		if err := h.saveQaseIDs(p); err != nil {
			return err
		}
		h.Notify("info", "Qase run %d: %s", id, title)

		return nil
	}

	err := waitQaseRuns(ctx, q, p.QaseTitles, requestID, 20*time.Second, a.cfg.QaseTimeout, p.QaseRunIDs, save)
	if err != nil && len(p.QaseRunIDs) > 0 {
		return fmt.Errorf("%w: resolve remaining Qase runs: %w", errResumeFailed, err)
	}

	return err
}

// preflight refuses a plan that cannot run and checks the Qase and jenkins credentials before
// dispatch, including workflow-only requests that could create Qase runs.
func (a *App) preflight(p *prepared) (qase *Qase, builders map[string]Builder, err error) {
	if !a.cfg.SkipJobs {
		if err = p.Plan.runnableError(); err != nil {
			return nil, nil, fmt.Errorf("not running: %w", err)
		}
	}

	checkRuns := !a.cfg.SkipWorkflows && slices.ContainsFunc(p.Plan.Workflows, isQaseWorkflow)
	if checkRuns || (!a.cfg.SkipJobs && jobsNeedQaseRun(p.Plan.Jobs)) {
		if qase, err = a.cfg.NewQase(); err != nil {
			return nil, nil, fmt.Errorf("resolve Qase runs: %w", err)
		}
	}
	if a.cfg.SkipJobs {
		return qase, nil, nil
	}
	if len(p.Plan.Jobs) > 0 {
		controllers := p.controllers
		if controllers == nil {
			controllers = a.controllerClients(p.Matrix)
		}
		if builders, err = buildersFor(p.Matrix, controllers, p.Plan.Jobs); err != nil {
			return nil, nil, err
		}
	}

	return qase, builders, nil
}

func jobsNeedQaseRun(jobs []JenkinsJob) bool {
	for i := range jobs {
		for _, v := range jobs[i].Params {
			if strings.Contains(v, "{{QASE_RUN_ID}}") {
				return true
			}
		}
	}

	return false
}

// dispatchWorkflows reports whether any workflow may have started, even when it fails: only a
// first dispatch rejected or never sent proves nothing did; a lost response may hide an accepted one.
func dispatchWorkflows(
	ctx context.Context,
	notify logFunc,
	gh *gitHub,
	workflows []workflowDispatch,
) (started bool, gates []GateRun, err error) {
	for i, w := range workflows {
		id, dErr := gh.Dispatch(ctx, w)
		if dErr != nil {
			nothing := errors.Is(dErr, errDispatchRejected) || errors.Is(dErr, errDispatchNotSent)

			return i > 0 || !nothing, gates, dErr
		}
		notify("info", "dispatched %s on %s@%s", w.Workflow, w.Repo, w.Ref)

		if w.Gate {
			if id == 0 {
				return true, gates, fmt.Errorf("gitHub returned no run id for %s: the jenkins jobs wait for it", w.Workflow)
			}
			gates = append(gates, GateRun{Repo: w.Repo, Workflow: w.Workflow, ID: id})
		}
	}

	return len(workflows) > 0, gates, nil
}

// errGateStopped: the run was stopped while it waited for a gate run; no job may start.
var errGateStopped = errors.New("stopped while waiting for the release checks")

// gateTimeout bounds the wait for a gate run: release-checks itself times out after 30 minutes.
const gateTimeout = 45 * time.Minute

// waitGates returns once every gate run succeeded; a run that ends otherwise stops the jenkins jobs.
func (a *App) waitGates(ctx context.Context, h *hooks, gh *gitHub, gates []GateRun) error {
	notify := h.Notify
	for _, g := range gates {
		notify("info", "waiting for %s run %d to pass before the jenkins jobs", g.Workflow, g.ID)

		link, err := a.waitGate(ctx, h, gh, g)
		if err != nil {
			return err
		}
		notify("info", "%s passed: %s", g.Workflow, link)
	}

	return nil
}

// waitGate polls one run until it completes, the run is stopped or the timeout; read errors are retried.
func (a *App) waitGate(ctx context.Context, h *hooks, gh *gitHub, g GateRun) (string, error) {
	notify := h.Notify
	deadline := time.Now().Add(gateTimeout)
	for {
		done, conclusion, link, readErr := gh.RunResult(ctx, g.Repo, g.ID)
		// A stop sent during the read wins over its answer, a green one included.
		if stopRequested(h.Stop) {
			return "", errGateStopped
		}
		if readErr != nil {
			notify("warn", "%s run %d: %v", g.Workflow, g.ID, readErr)
		} else if done {
			if conclusion != "success" {
				return "", fmt.Errorf("%s ended %s (%s): no jenkins job was started", g.Workflow, conclusion, link)
			}

			return link, nil
		}

		if time.Now().After(deadline) {
			return "", fmt.Errorf("%s run %d did not pass within %s: no jenkins job was started",
				g.Workflow, g.ID, gateTimeout)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-h.Stop:
			return "", errGateStopped
		case <-time.After(a.cfg.Poll):
		}
	}
}

// runJobs schedules jobs, or carries on resume (a saved run) when set, saving progress at each change.
func (a *App) runJobs(
	ctx context.Context,
	h *hooks,
	progress *Progress,
	matrix *Matrix,
	builders map[string]Builder,
	jobs []JenkinsJob,
	resume []JobRecord,
) error {
	s := &Scheduler{
		Builders:      builders,
		Limits:        matrix.Controller,
		Poll:          a.cfg.Poll,
		Notify:        h.Notify,
		Capacity:      h.Capacity,
		Stop:          h.Stop,
		Owner:         h.Owner,
		Triage:        h.Triage,
		DeepTriage:    h.Deep,
		Commands:      h.Commands,
		Help:          h.Help,
		Resume:        resume,
		ResumeStopped: progress.Stopped,
		Ready:         h.Ready,
		Go:            h.Go,
		LimitFor:      h.LimitFor,
		Journal: func(recs []JobRecord, stopped bool) error {
			progress.Stage, progress.Jobs, progress.Stopped = StageJobs, recs, stopped
			return h.save(progress)
		},
	}
	if h.SetStatus != nil {
		h.SetStatus(s.Status)
	}

	err := summarize(h.Notify, s.Run(ctx, jobs))
	if s.canceled {
		return errors.Join(err, fmt.Errorf("run interrupted: %w", ctx.Err()))
	}

	return err
}

// summarize reports every job's outcome and returns an error unless all passed (or were skipped).
func summarize(notify logFunc, outcomes []Outcome) error {
	failed := 0
	notify("info", "Summary:")
	for i := range outcomes {
		oc := &outcomes[i]
		status := oc.Result
		if oc.Err != nil {
			status = "ERROR: " + oc.Err.Error()
		}

		// SKIPPED is a person's decision to count the job as passed, not a failure.
		level := "info"
		if status != resultSuccess && status != ResultSkipped {
			failed++
			level = "warn"
		}

		notify(level, "  %-8s %-55s %s %s", status, oc.Job.Path, oc.Job.Version, oc.BuildURL)
	}

	if err := unreconciled(outcomes); err != nil {
		return fmt.Errorf("%d of %d jobs did not succeed; %w", failed, len(outcomes), err)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d jobs did not succeed", failed, len(outcomes))
	}

	return nil
}

func checkTags(ctx context.Context, gh *gitHub, req Request) error {
	var missing []string
	check := func(product string, tags []string) error {
		for _, t := range tags {
			ok, err := gh.TagExists(ctx, product, t)
			if err != nil {
				return err
			}
			if !ok {
				missing = append(missing, t)
			}
		}

		return nil
	}
	if err := check("k3s", req.K3s); err != nil {
		return err
	}
	if err := check("rke2", req.RKE2); err != nil {
		return err
	}

	if len(missing) > 0 {
		return fmt.Errorf("tags not found on gitHub: %s", strings.Join(missing, ", "))
	}

	return nil
}
