package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
	"github.com/rancher/distros-test-framework/internal/resources"
)

// claudeTriage is how the broker (and -triage-build) runs the skill.
func claudeTriage(o *options) (*releasebot.ClaudeTriage, error) {
	if o.triageManifest == "" {
		return nil, errors.New("triage needs -triage-manifest")
	}
	if o.triageSkillDir == "" {
		o.triageSkillDir = filepath.Join(o.triageWorkspace, "skill")
	}
	if err := releasebot.VerifySkill(o.triageSkillDir, o.triageManifest); err != nil {
		return nil, err
	}
	if o.triageMCP == "" {
		o.triageMCP = filepath.Join(o.triageWorkspace, "private", "mcp.json")
	}
	if err := releasebot.VerifyPrivate(o.triageMCP); err != nil {
		return nil, err
	}

	return &releasebot.ClaudeTriage{
		Command: o.triageCmd, Workspace: o.triageWorkspace, SkillDir: o.triageSkillDir,
		Manifest: o.triageManifest, Timeout: o.triageTimeout, QuickTimeout: o.triageQuickTimeout, QuickModel: o.triageModel,
		FullModel: o.triageFullModel, MCPConfig: o.triageMCP,
	}, nil
}

// logIdentity logs whose Bedrock sign-in the broker spends; a failure is logged, the first triage decides.
func logIdentity(ctx context.Context, sandbox string) {
	if os.Getenv("CLAUDE_SANDBOX_PROVIDER") != "bedrock" {
		return
	}

	identity, whoamiErr := bedrockIdentity(ctx, sandbox)
	if whoamiErr != nil {
		resources.LogLevel("warn", "%v", whoamiErr)
		return
	}

	resources.LogLevel("info", "bedrock identity: %s", identity)
}

// bedrockIdentity is whose Bedrock sign-in the sandbox spends, or why it has none (no image, no profile).
func bedrockIdentity(ctx context.Context, sandbox string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	whoami := exec.CommandContext(ctx, sandbox, "bedrock", "whoami", "--profile", "bedrock")
	whoami.Env = releasebot.SandboxEnv(os.Environ())
	out, whoamiErr := whoami.CombinedOutput()
	text := strings.Join(strings.Fields(string(out)), " ")
	if whoamiErr != nil {
		return "", fmt.Errorf("bedrock whoami failed (%w): %s", whoamiErr, text)
	}

	return text, nil
}

// signInTimeout bounds the wait for the person to approve the sign-in in the browser.
const signInTimeout = 10 * time.Minute

// signInAgain retries a triage once after a fresh Bedrock sign-in, as claude's awsAuthRefresh does.
func signInAgain(triage releasebot.TriageFunc, login func(context.Context) error) releasebot.TriageFunc {
	return func(ctx context.Context, req *releasebot.TriageRequest) (*releasebot.Verdict, error) {
		v, triageErr := triage(ctx, req)
		if !errors.Is(triageErr, releasebot.ErrSignInExpired) {
			return v, triageErr
		}

		resources.LogLevel("info", "bedrock sign-in expired: signing in again (approve it in the browser)")
		loginErr := login(ctx)
		if loginErr != nil {
			return nil, fmt.Errorf("%w (automatic sign-in failed: %w)", triageErr, loginErr)
		}

		return triage(ctx, req)
	}
}

// loginGrace is how long a canceled sign-in gets to stop before its process group is killed.
const loginGrace = 15 * time.Second

// stopLoginContainer stops the sign-in container the wrapper names after its pid.
var stopLoginContainer = func(pid int) {
	ctx, cancel := context.WithTimeout(context.Background(), loginGrace)
	defer cancel()

	name := fmt.Sprintf("claude-sandbox-%d", pid)
	_ = exec.CommandContext(ctx, "docker", "stop", "--time", "5", name).Run() //nolint:gosec // name built from a pid
}

// bedrockLogin runs the sandbox sign-in, which opens the page in the host's browser. Its output (the
// code to confirm) goes to the captain's terminal only, never into the error a triage summary shows.
func bedrockLogin(ctx context.Context, sandbox string) error {
	ctx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, sandbox, "bedrock", "login")
	cmd.Env = releasebot.SandboxEnv(os.Environ())
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	// the wrapper's docker run and its container outlive a killed wrapper: signal the whole group
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = loginGrace

	loginErr := cmd.Run()
	if ctx.Err() != nil && cmd.Process != nil {
		stopLoginContainer(cmd.Process.Pid)
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("bedrock login not approved within %s: %w", signInTimeout, ctx.Err())
	}
	if ctx.Err() != nil {
		return fmt.Errorf("bedrock login canceled: %w", ctx.Err())
	}
	if loginErr != nil {
		return fmt.Errorf("bedrock login: %w (its output is on the captain's terminal)", loginErr)
	}

	return nil
}

// runTriageBuild triages one build directly (no spool) and prints the verdict as JSON.
func runTriageBuild(o *options) error {
	// First: a build of a controller the broker's tools do not reach is refused, quick or full.
	j, err := newApp(o).TriageJenkins(o.triageBuild)
	if err != nil {
		return err
	}

	ct, err := claudeTriage(o)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	req := &releasebot.TriageRequest{Mode: releasebot.TriageQuick, BuildURL: o.triageBuild, Attempt: 1}
	if o.triageFull {
		req.Mode = releasebot.TriageFull
	}

	log, err := j.ConsoleText(ctx, o.triageBuild)
	if err != nil {
		return err
	}

	fail := releasebot.AnalyzeFailure(log)
	req.Excerpt = fail.Excerpt
	resources.LogLevel("info", "signature %q, excerpt %d chars, test failed %v", fail.Signature,
		len(req.Excerpt), fail.TestFailed)

	v, err := ct.Triage(ctx, req)
	if err != nil {
		return err
	}

	// What the bot would do: the verdict can only veto; a transient rule has to grant the rerun.
	d := releasebot.GateRerun(v.Decision(), &fail)
	rule := ""
	if r := releasebot.MatchTransient(&fail); r != nil {
		rule = r.ID
	}

	// The result is data (stdout, pipeable to jq); progress stays in the log.
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")

	return enc.Encode(map[string]any{
		"verdict":  v,
		"decision": map[string]any{"rerun": d.Rerun, "summary": d.Summary, "rule": rule},
	})
}

// runBroker answers the bot's triage requests one at a time until SIGINT/SIGTERM.
func runBroker(o *options) error {
	if o.triageSpool == "" {
		return errors.New("broker mode needs -triage-spool")
	}
	ct, err := claudeTriage(o)
	if err != nil {
		return err
	}

	release, err := releasebot.AcquireBrokerLock(o.triageSpool)
	if err != nil {
		return err
	}
	defer release()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logIdentity(ctx, o.triageCmd)
	resources.LogLevel("info", "triage broker serving %s (skill %s)", o.triageSpool, o.triageSkillDir)
	b := &releasebot.Broker{Spool: o.triageSpool, Triage: ct.Triage, Poll: 5 * time.Second, Logf: resources.LogLevel}

	return b.Serve(ctx)
}
