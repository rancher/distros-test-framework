package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
	"github.com/rancher/distros-test-framework/internal/pkg/releasebot/triageeval"
)

type runOptions struct {
	cases, out, replay, baseline string
	suites, tags                 []string
	trials, judgeTrials          int
	maxCost, maxSpend            float64
	maxSeconds                   int
	judge, fixtures              bool
	judgeModel, judgeWorkspace   string

	triageCmd, workspace, skillDir, manifest, mcpConfig, quickModel string
	quickTimeout                                                    time.Duration
}

func parseRunFlags(args []string) (*runOptions, error) {
	home, _ := os.UserHomeDir()
	evals := filepath.Join(home, "releasebot", "evals")
	o := &runOptions{}
	var suites, tags string

	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.StringVar(&o.cases, "cases", filepath.Join(evals, "cases"), "directory of case files (private real cases by default)")
	fs.BoolVar(&o.fixtures, "fixtures", false, "run the built-in synthetic fixtures instead of -cases (rb pin does)")
	fs.StringVar(&suites, "suite", "", "comma-separated suites to run (default all)")
	fs.StringVar(&tags, "tag", "", "comma-separated tags; a case runs when it has one of them")
	fs.IntVar(&o.trials, "trials", 3, "trials per case: pass^k needs every one right")
	fs.StringVar(&o.out, "out", filepath.Join(evals, "runs", time.Now().UTC().Format("20060102-150405")), "run directory")
	fs.StringVar(&o.replay, "replay", "", "regrade the verdicts recorded in this run directory, without model calls")
	fs.StringVar(&o.baseline, "baseline", "", "report.json of an earlier run; a regression fails the run")
	fs.BoolVar(&o.judge, "judge", false, "score summaries and evidence with the model judge (spends Bedrock)")
	fs.StringVar(&o.judgeModel, "judge-model", "opus", "the judge's model: not the one under test")
	fs.IntVar(&o.judgeTrials, "judge-trials", 1, "judge only the first n trials of each case")
	fs.StringVar(&o.judgeWorkspace, "judge-workspace", filepath.Join(evals, "judge-workspace"),
		"empty directory under $HOME the judge's sandbox mounts (kept, so its state volume is reused)")
	fs.Float64Var(&o.maxCost, "max-cost", 0.5, "budget grader: dollars per quick triage")
	fs.IntVar(&o.maxSeconds, "max-seconds", 90, "budget grader: seconds per quick triage")
	fs.Float64Var(&o.maxSpend, "max-spend", 20, "stop the run before model calls cost more dollars than this")
	addTriageFlags(fs, o, home)

	parseErr := fs.Parse(args)
	if parseErr != nil {
		return nil, parseErr
	}
	o.suites, o.tags = splitList(suites), splitList(tags)

	return o, nil
}

// addTriageFlags mirrors releasebot's broker flags, so a live run calls the model exactly as the bot does.
func addTriageFlags(fs *flag.FlagSet, o *runOptions, home string) {
	fs.StringVar(&o.triageCmd, "triage-cmd", "claude-sandbox", "the claude-sandbox command")
	fs.StringVar(&o.workspace, "triage-workspace", filepath.Join(home, "releasebot-triage"), "the sandbox's workspace")
	fs.StringVar(&o.skillDir, "triage-skill-dir", "", "the pinned skill (default <workspace>/skill)")
	fs.StringVar(&o.manifest, "triage-manifest", "",
		"sha256 manifest the skill must match (ops/releasebot/triage-skill.sha256)")
	fs.StringVar(&o.mcpConfig, "triage-mcp-config", "",
		"the MCP config the model may not read (default <workspace>/private/mcp.json)")
	fs.StringVar(&o.quickModel, "triage-quick-model", "sonnet", "quick triage's model, as -triage-quick-model in releasebot")
	fs.DurationVar(&o.quickTimeout, "triage-quick-timeout", 2*time.Minute, "limit of one quick triage")
}

func splitList(s string) []string {
	var out []string
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}

	return out
}

// triager returns the replay of a recorded run, or the live ClaudeTriage checked as releasebot checks it.
func (o *runOptions) triager(cases []*triageeval.Case) (triageeval.TriagerFor, string, error) {
	if o.replay != "" {
		return o.replayTriager(cases)
	}

	if o.manifest == "" {
		return nil, "", errors.New("a live run needs -triage-manifest (or -replay a recorded run)")
	}
	if o.skillDir == "" {
		o.skillDir = filepath.Join(o.workspace, "skill")
	}
	if o.mcpConfig == "" {
		o.mcpConfig = filepath.Join(o.workspace, "private", "mcp.json")
	}
	checkErr := errors.Join(releasebot.VerifySkill(o.skillDir, o.manifest), releasebot.VerifyPrivate(o.mcpConfig))
	if checkErr != nil {
		return nil, "", fmt.Errorf("triage setup: %w", checkErr)
	}

	ct := &releasebot.ClaudeTriage{
		Command: o.triageCmd, Workspace: o.workspace, SkillDir: o.skillDir, Manifest: o.manifest,
		Timeout: o.quickTimeout, QuickTimeout: o.quickTimeout, QuickModel: o.quickModel, MCPConfig: o.mcpConfig,
	}

	return triageeval.LiveTriager(ct), "live " + o.quickModel, nil
}

// replayTriager refuses a replay that would write over its own records or answer a trial it never recorded.
func (o *runOptions) replayTriager(cases []*triageeval.Case) (triageeval.TriagerFor, string, error) {
	from, fromErr := filepath.Abs(o.replay)
	to, toErr := filepath.Abs(o.out)
	if fromErr != nil || toErr != nil || from == to {
		return nil, "", fmt.Errorf("-out must be a new directory, not the replayed run %s", o.replay)
	}

	records, loadErr := triageeval.LoadRecords(filepath.Join(o.replay, "records.jsonl"))
	if loadErr != nil {
		return nil, "", loadErr
	}
	missing := triageeval.MissingRecords(records, cases, o.trials)
	if len(missing) > 0 {
		return nil, "", fmt.Errorf("the replayed run has no verdict for %d trials (%s): replay it with its own "+
			"-trials and cases", len(missing), strings.Join(missing[:min(len(missing), 5)], ", "))
	}

	return triageeval.ReplayTriager(records), "replay of " + o.replay, nil
}

func harvestCommand(ctx context.Context, args []string) error {
	home, _ := os.UserHomeDir()
	var labels, out, controller, matrix string
	fs := flag.NewFlagSet("harvest", flag.ContinueOnError)
	fs.StringVar(&matrix, "matrix", filepath.Join(home, "releasebot", "current", "matrix.yaml"),
		"the pinned matrix: the controller's URL, the only host that gets its credential")
	fs.StringVar(&labels, "labels", "", "a captain's triage.json: build URL to note")
	fs.StringVar(&out, "out", filepath.Join(home, "releasebot", "evals", "drafts"), "private directory for the drafts")
	fs.StringVar(&controller, "controller", "mower", "Jenkins controller: JENKINS_<NAME>_URL and _AUTH (user:token)")
	if parseErr := fs.Parse(args); parseErr != nil {
		return parseErr
	}

	raw, readErr := os.ReadFile(labels)
	if readErr != nil {
		return fmt.Errorf("read labels: %w", readErr)
	}
	var byURL map[string]string
	if decodeErr := json.Unmarshal(raw, &byURL); decodeErr != nil {
		return fmt.Errorf("decode labels %s: %w", labels, decodeErr)
	}

	name := strings.ToUpper(controller)
	user, token, ok := strings.Cut(os.Getenv("JENKINS_"+name+"_AUTH"), ":")
	if !ok {
		return fmt.Errorf("set JENKINS_%s_AUTH (user:token), as releasebot reads it", name)
	}
	baseURL, urlErr := controllerURL(controller, os.Getenv("JENKINS_"+name+"_URL"), matrix)
	if urlErr != nil {
		return urlErr
	}

	ids, harvestErr := triageeval.Harvest(ctx, releasebot.NewJenkins(baseURL, user, token), byURL, out)
	fmt.Printf("%d drafts in %s: label each (expect, cause), set label.status to confirmed, then move it under cases/\n",
		len(ids), out)

	return harvestErr
}

// controllerURL is where the credential may go: JENKINS_<NAME>_URL, else the pinned matrix, never the
// labels file, whose URLs the Jenkins client then refuses unless they are on this host.
func controllerURL(controller, override, matrixPath string) (string, error) {
	base := override
	if base == "" {
		m, loadErr := releasebot.LoadMatrixWithRef(matrixPath, "")
		if loadErr != nil {
			return "", fmt.Errorf("controller URL: set JENKINS_%s_URL or pass -matrix: %w",
				strings.ToUpper(controller), loadErr)
		}
		base = m.Controller[controller].URL
	}

	u, parseErr := url.Parse(base)
	if parseErr != nil || u.Scheme != "https" || u.Host == "" {
		return "", fmt.Errorf("controller %s URL %q is not an https URL", controller, base)
	}

	return base, nil
}
