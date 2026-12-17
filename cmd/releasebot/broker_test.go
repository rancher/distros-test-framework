package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/releasebot"
)

// -triage-build refuses a Baler build, quick or full, before reading its log or starting the agent,
// whose tools and prompt are jenkins-mower's; a Mower build passes on to the next check.
func TestTriageBuildRefusesOtherControllers(t *testing.T) {
	dir := t.TempDir()
	matrix := filepath.Join(dir, "matrix.yaml")
	body := "controllers:\n  mower: {url: https://mower.example, maxConcurrent: 1}\n" +
		"  baler: {url: https://baler.example, maxConcurrent: 1}\njobs: []\n"
	if err := os.WriteFile(matrix, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	// Credentials for both: the refusal is about the agent's tools, not a missing token.
	t.Setenv("JENKINS_MOWER_AUTH", "u:t")
	t.Setenv("JENKINS_BALER_AUTH", "u:t")

	for _, full := range []bool{false, true} {
		o := &options{
			matrixPath: matrix, triageWorkspace: dir, triageFull: full,
			triageBuild: "https://baler.example/job/k3s-tests/job/k3s_tarball/7/",
		}
		triageErr := runTriageBuild(o)
		if triageErr == nil || !strings.Contains(triageErr.Error(), "mower builds only") {
			t.Fatalf("full=%v: a baler build must be refused before triage, got %v", full, triageErr)
		}
	}

	o := &options{matrixPath: matrix, triageWorkspace: dir, triageBuild: "https://mower.example/job/x/1/"}
	triageErr := runTriageBuild(o)
	if triageErr == nil || !strings.Contains(triageErr.Error(), "-triage-manifest") {
		t.Fatalf("a mower build must pass the controller check (and stop at the manifest), got %v", triageErr)
	}
}

// An expired sign-in signs in again and retries once; any other error, or a failed sign-in, is returned.
func TestSignInAgain(t *testing.T) {
	expired := errors.New("expired")
	other := errors.New("other")

	cases := []struct {
		name       string
		first      error
		login      error
		wantLogins int
		wantErr    error
	}{
		{"other error", other, nil, 0, other},
		{"expired, sign-in ok", releasebot.ErrSignInExpired, nil, 1, nil},
		{"expired, sign-in fails", releasebot.ErrSignInExpired, expired, 1, expired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls, logins := 0, 0
			triage := func(context.Context, *releasebot.TriageRequest) (*releasebot.Verdict, error) {
				calls++
				if calls == 1 {
					return nil, tc.first
				}

				return &releasebot.Verdict{}, nil
			}
			login := func(context.Context) error {
				logins++

				return tc.login
			}

			v, err := signInAgain(triage, login)(context.Background(), &releasebot.TriageRequest{})

			if logins != tc.wantLogins {
				t.Fatalf("logins = %d, want %d", logins, tc.wantLogins)
			}
			if tc.wantErr == nil && (err != nil || v == nil) {
				t.Fatalf("got (%v, %v), want the retried verdict", v, err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// A canceled sign-in ends the whole process group (the wrapper's docker run outlives it) and stops
// the container quickly; a failed one never copies its output (the sign-in code) into the error.
func TestBedrockLogin(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	fake := filepath.Join(dir, "claude-sandbox")
	script := "#!/bin/sh\necho 'go to https://x.signin.aws/a and enter the code AB-CD'\n" +
		"[ -n \"$FAIL\" ] && exit 1\nsleep 300 &\necho $! > " + pidFile + "\nwait\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	stopped := 0
	defer func(orig func(int)) { stopLoginContainer = orig }(stopLoginContainer)
	stopLoginContainer = func(int) { stopped++ }

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, cancel)
	start := time.Now()
	err := bedrockLogin(ctx, fake)

	if err == nil || time.Since(start) > 5*time.Second || stopped != 1 {
		t.Fatalf("canceled login: err=%v after %s, container stops=%d", err, time.Since(start), stopped)
	}
	raw, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatal(readErr)
	}
	var child int
	if _, scanErr := fmt.Sscan(string(raw), &child); scanErr != nil {
		t.Fatal(scanErr)
	}
	if syscall.Kill(child, 0) == nil {
		t.Fatalf("the wrapper's child %d is still running", child)
	}

	t.Setenv("FAIL", "1")
	err = bedrockLogin(context.Background(), fake)
	if err == nil || strings.Contains(err.Error(), "AB-CD") {
		t.Fatalf("failed login error must not carry the code: %v", err)
	}
}

// The sign-in check runs the sandbox without the captain's overrides, as the triage does.
func TestBedrockIdentityDropsSandboxOverrides(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "claude-sandbox")
	script := "#!/bin/sh\necho \"arn:aws:sts::1:assumed-role/bedrock-user-x/x keys=$CLAUDE_SANDBOX_KEYS_DIR\"\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_SANDBOX_KEYS_DIR", "/home/captain/jenkins-keys")

	who, err := bedrockIdentity(t.Context(), fake)
	if err != nil || !strings.HasSuffix(who, "keys=") {
		t.Fatalf("whoami saw the keys override: %q, %v", who, err)
	}
}
