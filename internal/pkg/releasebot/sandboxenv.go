package releasebot

import (
	"slices"
	"strings"
)

// SandboxOverrides are claude-sandbox settings no sandbox the bot starts takes from its environment:
// another workspace, the SSH keys, the secret and path guards, another image or a host runner.
var SandboxOverrides = []string{
	"CLAUDE_SANDBOX_WS", "CLAUDE_SANDBOX_KEYS_DIR", "CLAUDE_SANDBOX_ALLOW_SECRETS", "CLAUDE_SANDBOX_ALLOW_BROAD",
	"CLAUDE_SANDBOX_IMAGE", "CLAUDE_SANDBOX_RUNNER_COMMAND", "CLAUDE_SANDBOX_RUNNER_BROKER", "CLAUDE_SANDBOX_PR_RUNNER",
}

// SandboxEnv is env without SandboxOverrides: the environment of every claude-sandbox call.
func SandboxEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return slices.Contains(SandboxOverrides, key)
	})
}
