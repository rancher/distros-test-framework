package releasebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// RunningBuilds are the URLs of the bot's builds (described botMark, by any captain) running on the
// controller now, each once: a person's build does not cap the bump batch.
func (j *jenkins) RunningBuilds(ctx context.Context) ([]string, error) {
	return j.runningBuilds(ctx, true)
}

// AllRunningBuilds are the URLs of every build running on the controller now, a person's included.
func (j *jenkins) AllRunningBuilds(ctx context.Context) ([]string, error) {
	return j.runningBuilds(ctx, false)
}

func (j *jenkins) runningBuilds(ctx context.Context, botOnly bool) ([]string, error) {
	var c struct {
		Computer []struct {
			Executors       []executor `json:"executors"`
			OneOffExecutors []executor `json:"oneOffExecutors"`
		} `json:"computer"`
	}
	u := j.BaseURL + "/computer/api/json?depth=2&tree=computer%5Bexecutors%5BcurrentExecutable%5Burl,description" +
		"%5D%5D,oneOffExecutors%5BcurrentExecutable%5Burl,description%5D%5D%5D"
	if getErr := j.getJSON(ctx, u, &c); getErr != nil {
		return nil, getErr
	}

	seen := map[string]bool{}
	var builds []string
	for _, node := range c.Computer {
		for _, e := range append(node.Executors, node.OneOffExecutors...) {
			if e.CurrentExecutable == nil || e.CurrentExecutable.URL == "" ||
				botOnly && !strings.HasPrefix(e.CurrentExecutable.Description, botMark) {
				continue
			}
			if b := strings.TrimRight(e.CurrentExecutable.URL, "/") + "/"; !seen[b] {
				seen[b] = true
				builds = append(builds, b)
			}
		}
	}

	return builds, nil
}

type executor struct {
	CurrentExecutable *struct {
		URL         string `json:"url"`
		Description string `json:"description"`
	} `json:"currentExecutable"`
}

// BuildLimit adjusts the controller limit using only confirmed Jenkins build URLs for this run.
type BuildLimit func(controller string, configured int, builds []string) int

// ControllerLimit caches the count of other builds. An unreadable bot list counts as busy.
func ControllerLimit(
	bot, all func(context.Context) ([]string, error), busy, idle int, ttl time.Duration,
) BuildLimit {
	var (
		mu                  sync.Mutex
		at                  time.Time
		botOthers, anyOther int
	)
	count := func(list func(context.Context) ([]string, error), ours []string) int {
		if list == nil {
			return -1
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		builds, listErr := list(ctx)
		if listErr != nil {
			return -1
		}

		others := 0
		for _, b := range builds {
			oursRunning := slices.ContainsFunc(ours, func(u string) bool {
				return strings.TrimRight(u, "/") == strings.TrimRight(b, "/")
			})
			if !oursRunning {
				others++
			}
		}

		return others
	}

	return func(_ string, configured int, ours []string) int {
		mu.Lock()
		defer mu.Unlock()

		if at.IsZero() || time.Since(at) > ttl {
			at = time.Now()
			botOthers, anyOther = count(bot, ours), count(all, ours)
		}
		if busy > 0 && botOthers != 0 {
			return min(configured, busy)
		}
		if idle > configured && anyOther == 0 {
			return idle
		}

		return configured
	}
}

// BumpRun is a bump run's plan and jobs, saved for its resume and MDs; Final is the progress it ended
// with, kept until the MDs are written.
type BumpRun struct {
	Plan  *BumpPlan    `json:"plan"`
	Jobs  []JenkinsJob `json:"jobs"`
	Final *Progress    `json:"final,omitempty"`
}

// BumpJobs turns the plan's targets into the version-bump jobs (one per product and branch).
func BumpJobs(plan *BumpPlan, cfg *BumpConfig, dtfRef string) ([]JenkinsJob, error) {
	jobs := make([]JenkinsJob, 0, len(plan.Targets))
	for _, t := range plan.Targets {
		j, jobErr := t.Job(cfg, cfg.Controller, dtfRef)
		if jobErr != nil {
			return nil, fmt.Errorf("%s %s: %w", t.Product, t.Branch, jobErr)
		}
		jobs = append(jobs, j)
	}

	return jobs, nil
}

// SaveBumpRun and LoadBumpRun keep the BumpRun beside the run's state (owner-only).
func SaveBumpRun(path string, run *BumpRun) error {
	raw, marshalErr := json.MarshalIndent(run, "", " ")
	if marshalErr != nil {
		return marshalErr
	}
	if mkErr := os.MkdirAll(filepath.Dir(path), 0o700); mkErr != nil {
		return mkErr
	}

	return writeDurable(path, raw)
}

func LoadBumpRun(path string) (*BumpRun, error) {
	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		return nil, readErr
	}

	var run BumpRun
	if decodeErr := json.Unmarshal(raw, &run); decodeErr != nil {
		return nil, fmt.Errorf("read the bump run %s: %w", path, decodeErr)
	}

	return &run, nil
}

// PrepareJobs makes a plan of just these jobs (no workflows, no Qase): the bump run executes it like a
// release run, with its state, resume and terminal commands.
func (a *App) PrepareJobs(jobs []JenkinsJob) (*prepared, error) {
	matrix, matrixErr := a.loadMatrix()
	if matrixErr != nil {
		return nil, matrixErr
	}
	if !a.cfg.SkipWorkflows {
		return nil, errors.New("a jobs-only plan needs SkipWorkflows")
	}

	now := time.Now()
	plan := &Plan{RequestID: newRequestID(now), Jobs: jobs, SkipWorkflows: true}

	return &prepared{Plan: plan, Matrix: matrix, GitHub: a.cfg.NewGitHub(a.cfg.GitHubToken)}, nil
}

// ControllerBusyLimit checks the load on a single controller for a bump run.
func (a *App) ControllerBusyLimit(controller string, busy int) (BuildLimit, error) {
	matrix, matrixErr := a.loadMatrix()
	if matrixErr != nil {
		return nil, matrixErr
	}

	clients := a.controllerClients(matrix)
	j := clients[controller]
	if j == nil {
		return nil, fmt.Errorf("no credentials for controller %s (JENKINS_%s_AUTH)", controller, strings.ToUpper(controller))
	}

	idle := matrix.Controller[controller].IdleMaxConcurrent

	return ControllerLimit(j.RunningBuilds, j.AllRunningBuilds, busy, idle, 2*time.Minute), nil
}

// ReleaseLimit checks each controller that has credentials.
func (a *App) ReleaseLimit(busy int) (BuildLimit, error) {
	matrix, matrixErr := a.loadMatrix()
	if matrixErr != nil {
		return nil, matrixErr
	}

	limits := map[string]BuildLimit{}
	for name, j := range a.controllerClients(matrix) {
		idle := matrix.Controller[name].IdleMaxConcurrent
		limits[name] = ControllerLimit(j.RunningBuilds, j.AllRunningBuilds, busy, idle, 2*time.Minute)
	}

	return func(controller string, configured int, ours []string) int {
		if limit, ok := limits[controller]; ok {
			return limit(controller, configured, ours)
		}

		return configured
	}, nil
}

// BuildParams are the parameters a build ran with.
func (j *jenkins) BuildParams(ctx context.Context, buildURL string) (map[string]string, error) {
	var b struct {
		Actions []struct {
			Parameters []struct {
				Name  string `json:"name"`
				Value any    `json:"value"`
			} `json:"parameters"`
		} `json:"actions"`
	}
	paramsURL := strings.TrimRight(buildURL, "/") + "/api/json?tree=actions%5Bparameters%5Bname,value%5D%5D"
	if getErr := j.getJSON(ctx, paramsURL, &b); getErr != nil {
		return nil, getErr
	}

	params := map[string]string{}
	for _, a := range b.Actions {
		for _, p := range a.Parameters {
			params[p.Name] = fmt.Sprint(p.Value)
		}
	}

	return params, nil
}

// BumpResults reads the consoles of the run's passed jobs, by product and then branch, and names the
// jobs that did not pass (their bumps stay out of the MDs).
func (a *App) BumpResults(ctx context.Context, run *BumpRun, progress *Progress) (
	results map[string]map[string]*BranchResult, notPassed []string, err error,
) {
	targets := map[string]*BumpTarget{}
	for _, t := range run.Plan.Targets {
		targets[t.Name()] = t
	}

	results = map[string]map[string]*BranchResult{}
	for i := range progress.Jobs {
		rec := &progress.Jobs[i]
		t := targets[rec.Job.Name]
		if t == nil {
			continue
		}
		if rec.Result != resultSuccess || rec.BuildURL == "" {
			state := strings.ToLower(rec.State + " " + rec.Result)
			notPassed = append(notPassed, fmt.Sprintf("%s %s (%s)", t.Product, t.Branch, state))
			continue
		}

		j, jenkinsErr := a.JenkinsForBuild(rec.BuildURL)
		if jenkinsErr != nil {
			return nil, nil, jenkinsErr
		}
		console, consoleErr := j.ConsoleText(ctx, rec.BuildURL)
		if consoleErr != nil {
			return nil, nil, fmt.Errorf("console of %s %s: %w", t.Product, t.Branch, consoleErr)
		}
		params, paramsErr := j.BuildParams(ctx, rec.BuildURL)
		if paramsErr != nil {
			return nil, nil, fmt.Errorf("parameters of %s %s: %w", t.Product, t.Branch, paramsErr)
		}

		version, checks := ParseBumpConsole(console)
		clusterNodes, clusterPods := ParseClusterHealth(console)
		why := missingEvidence(t.Checks, version, checks)
		if why == "" && (len(clusterNodes) == 0 || len(clusterPods) == 0) {
			why = "no cluster nodes or pods"
		}
		if why != "" {
			notPassed = append(notPassed, fmt.Sprintf("%s %s (passed, but its console shows %s)", t.Product, t.Branch, why))
			continue
		}

		if results[t.Product] == nil {
			results[t.Product] = map[string]*BranchResult{}
		}
		nodes, flags := clusterConfig(params["TFVARS"])
		// by job: a branch has one per CNI install
		results[t.Product][t.Name()] = &BranchResult{
			Target: t, Version: version, NodeOS: params["NODE_OS"], Arch: params["ARCH"], Results: checks,
			Nodes: nodes, Flags: flags, ClusterNodes: clusterNodes, ClusterPods: clusterPods,
		}
	}

	return results, notPassed, nil
}

var (
	tfvarsServerFlags = regexp.MustCompile(`(?m)^\s*server_flags\s*=\s*"(.*)"\s*$`)
	tfvarsNodes       = regexp.MustCompile(`(?s)count\s*=\s*(\d+)\s*role\s*=\s*\[([^\]]*)\]`)
)

// clusterConfig is the cluster a qainfra job's TFVARS build: its node groups ("1 node: etcd, cp,
// worker") and the server flags, one per line; empty when the build has no TFVARS.
func clusterConfig(tfvars string) (nodes, flags string) {
	var groups []string
	for _, m := range tfvarsNodes.FindAllStringSubmatch(tfvars, -1) {
		roles := strings.Fields(strings.NewReplacer(`"`, " ", ",", " ").Replace(m[2]))
		groups = append(groups, fmt.Sprintf("%s node: %s", m[1], strings.Join(roles, ", ")))
	}

	if m := tfvarsServerFlags.FindStringSubmatch(tfvars); m != nil {
		flags = strings.NewReplacer(`\n`, "\n", `\"`, `"`).Replace(m[1])
	}

	return strings.Join(groups, "; "), strings.TrimSpace(flags)
}

// missingEvidence is what the console lacks for the MD (its version line, or a check's own output), or
// "": the MD shows only what the job printed.
func missingEvidence(checks []BumpCheck, version string, results []BumpResult) string {
	if version == "" {
		return "no version line"
	}
	for _, c := range checks {
		output := resultFor(results, &c).Output
		if len(output) == 0 {
			return "no output for " + c.What
		}
		if fields := strings.Fields(c.What); len(fields) >= 2 && fields[1] == "image" && !hasImageTag(output, c.Expected) {
			return "no exact tag for " + c.What
		}
	}

	return ""
}

// Check the actual image or chart value even for saved jobs that used a substring assertion.
func hasImageTag(output []string, expected string) bool {
	for _, line := range output {
		value, _, _ := strings.Cut(line, "#")
		for _, field := range strings.Fields(value) {
			ref := strings.Trim(field, `"'`)
			if strings.HasPrefix(expected, "rancher/") {
				ref, _, _ = strings.Cut(ref, "@")
				if strings.HasSuffix(ref, "/"+expected) {
					return true
				}
			}

			if ref == expected {
				return true
			}
		}
	}

	return false
}

// WriteBumpMDs writes <dir>/<product>-bumps-release-<month>.md (or a free -N name) for each product
// with a validated bump and returns the files written.
func WriteBumpMDs(dir string, plan *BumpPlan, results map[string]map[string]*BranchResult) ([]string, error) {
	var files []string
	for _, product := range []string{"k3s", "rke2"} {
		md, renderErr := RenderBumpMD(product, plan.Month, plan.Groups, results[product])
		if renderErr != nil {
			return files, fmt.Errorf("%s MD: %w", product, renderErr)
		}
		if md == "" {
			continue
		}

		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			return files, mkErr
		}
		file := freeMDPath(dir, product, plan.Month)
		if writeErr := writeDurable(file, []byte(md)); writeErr != nil {
			return files, writeErr
		}
		files = append(files, file)
	}

	return files, nil
}

// freeMDPath is the month's MD name, or the next free "-2", "-3" one: an earlier MD (not posted yet,
// or edited) is never overwritten.
func freeMDPath(dir, product, month string) string {
	file := filepath.Join(dir, fmt.Sprintf("%s-bumps-release-%s.md", product, month))
	for n := 2; ; n++ {
		if _, statErr := os.Lstat(file); errors.Is(statErr, os.ErrNotExist) {
			return file
		}
		file = filepath.Join(dir, fmt.Sprintf("%s-bumps-release-%s-%d.md", product, month, n))
	}
}
