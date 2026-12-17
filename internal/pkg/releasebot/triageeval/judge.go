package triageeval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

// Judge scores verdicts with a model through claude-sandbox, with every tool denied.
type Judge struct {
	// Command is the claude-sandbox wrapper the triage uses; Model should differ from the triage's model.
	Command string
	Model   string
	Timeout time.Duration
	// Dir is an empty directory for the sandbox to mount: the judge reads no files.
	Dir string

	// run replaces the sandbox call in tests.
	run func(ctx context.Context, args []string, stdin string) ([]byte, error)
}

var judgeDeniedTools = []string{
	"Bash", "Read", "Write", "Edit", "Glob", "Grep", "NotebookEdit", "WebFetch", "WebSearch", "Agent", "Skill",
	"TodoWrite",
}

// unknownJudgeUSD is charged for a judge call that returned no cost (it failed); an Opus call's high end.
const unknownJudgeUSD = 0.30

// cancelGrace lets a canceled sandbox stop its container before it is killed.
const cancelGrace = 30 * time.Second

// Grade returns the judge's scores for a trial with a verdict, or nil when there is nothing to judge.
func (j *Judge) Grade(ctx context.Context, c *Case, t *Trial, budget *Budget) *JudgeResult {
	if t.Verdict == nil {
		return nil
	}
	if stopErr := budget.exceeded(); stopErr != nil {
		return &JudgeResult{Error: stopErr.Error()}
	}

	// The envelope reports the call's cost also after a failed exit, so it is read whatever happened.
	out, runErr := j.call(ctx, j.args(), judgePrompt(c, t))
	res, cost, parseErr := parseJudge(out)
	if cost <= 0 {
		cost = unknownJudgeUSD
	}
	budget.charge(cost)

	failErr := runErr
	if runErr == nil {
		failErr = parseErr
	}
	if failErr != nil {
		why := fmt.Sprintf("judge %s#%d: %v", t.Case, t.N, failErr)

		return &JudgeResult{Error: Scrub(why, c.hidden()), CostUSD: cost}
	}

	for k, reason := range res.Reasons {
		res.Reasons[k] = Scrub(reason, c.hidden())
	}
	res.decide()

	return res
}

// JudgeAll judges the first perCase trials of each case; the budget stops it like the triage.
func JudgeAll(ctx context.Context, j *Judge, cases []*Case, trials []*Trial, perCase int, budget *Budget) {
	byID := map[string]*Case{}
	for _, c := range cases {
		byID[c.ID] = c
	}

	for _, t := range trials {
		c := byID[t.Case]
		if c == nil || t.N > max(perCase, 1) || ctx.Err() != nil {
			continue
		}
		t.Judge = j.Grade(ctx, c, t, budget)
	}
}

func (j *Judge) args() []string {
	args := []string{
		"-p", "--output-format", "json", "--json-schema", judgeSchema(), "--no-session-persistence",
		"--permission-mode", "dontAsk", "--strict-mcp-config", "--model", j.Model, "--disallowedTools",
	}

	return append(args, judgeDeniedTools...)
}

func (j *Judge) call(ctx context.Context, args []string, stdin string) ([]byte, error) {
	if j.run != nil {
		return j.run(ctx, args, stdin)
	}

	timeout := j.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	return runSandbox(ctx, j.Command, j.Dir, args, stdin)
}

// runSandbox signals the whole process group, as ClaudeTriage does, so docker passes the stop on.
func runSandbox(ctx context.Context, command, dir string, args []string, stdin string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, command, args...) //nolint:gosec // operator's -triage-cmd; args built here
	cmd.Dir = dir
	cmd.Env = releasebot.SandboxEnv(os.Environ())
	cmd.Stdin = strings.NewReader(stdin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = cancelGrace

	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	if ctx.Err() != nil && cmd.Process != nil {
		//nolint:gosec // a fixed binary and the container name claude-sandbox gives its run
		stopErr := exec.Command("docker", "stop", "claude-sandbox-"+strconv.Itoa(cmd.Process.Pid)).Run()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		runErr = errors.Join(runErr, ctx.Err(), stopErr)
	}
	if runErr != nil {
		why := lastLine(stderr.String())
		if why == "" {
			why = outputText(stdout.Bytes())
		}

		return stdout.Bytes(), fmt.Errorf("%s: %w: %s", command, runErr, why)
	}

	return stdout.Bytes(), nil
}

// parseJudge reads claude's --output-format json envelope and checks every rubric score. The cost is the
// CLI's (total_cost_usd), never a value in the answer, and it is returned for an unusable answer too.
func parseJudge(raw []byte) (*JudgeResult, float64, error) {
	raw = skipNotices(raw)

	var env struct {
		IsError          bool            `json:"is_error"`
		Result           string          `json:"result"`
		StructuredOutput json.RawMessage `json:"structured_output"`
		CostUSD          float64         `json:"total_cost_usd"`
	}
	envErr := json.Unmarshal(raw, &env)
	if envErr != nil {
		return nil, 0, fmt.Errorf("output is not JSON: %w", envErr)
	}
	if env.IsError {
		return nil, env.CostUSD, fmt.Errorf("claude reported an error: %s", lastLine(env.Result))
	}

	body := env.StructuredOutput
	if len(body) == 0 || string(body) == "null" {
		body = json.RawMessage(env.Result)
	}
	var answer struct {
		Scores  map[string]int    `json:"scores"`
		Reasons map[string]string `json:"reasons"`
	}
	decodeErr := json.Unmarshal(body, &answer)
	if decodeErr != nil {
		return nil, env.CostUSD, fmt.Errorf("scores do not match the schema: %w", decodeErr)
	}

	for _, d := range Rubric {
		score, ok := answer.Scores[d.Key]
		if !ok || score < 0 || score > 3 {
			return nil, env.CostUSD, fmt.Errorf("score %q missing or outside 0-3", d.Key)
		}
	}

	return &JudgeResult{Scores: answer.Scores, Reasons: answer.Reasons, CostUSD: env.CostUSD}, env.CostUSD, nil
}

// outputText is what an error may quote of stdout: the envelope's decoded result when it is claude's JSON,
// since a scrub cannot match a value JSON-escaped, else the last line.
func outputText(stdout []byte) string {
	var env struct {
		Result string `json:"result"`
	}
	if json.Unmarshal(bytes.TrimSpace(skipNotices(stdout)), &env) == nil {
		return lastLine(env.Result)
	}

	return lastLine(string(stdout))
}

// skipNotices drops the sandbox's leading ">>" lines (a fresh volume prints "settings.json seeded" on stdout).
func skipNotices(raw []byte) []byte {
	for bytes.HasPrefix(raw, []byte(">>")) {
		_, raw, _ = bytes.Cut(raw, []byte("\n"))
	}

	return raw
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		s = s[i+1:]
	}

	return s[:min(len(s), 300)]
}
