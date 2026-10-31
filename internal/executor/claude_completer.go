package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/secrets"
)

// ErrClaudeSecretNotFound indicates no Claude credentials (API key or OAuth token) were found.
var ErrClaudeSecretNotFound = errors.New("executor: claude credentials not found")

// claudeCompleter is the Claude-CLI single-shot Completer (ADR 059). It runs
// `claude -p <prompt>` in an isolated temp HOME and returns stdout: the ClaudeCLI
// executor without the worktree/branch/commit machinery. Auth mirrors
// NewClaudeCLIFromEntry: cloud entries resolve ProviderToken(); local (translation-proxy)
// entries set ANTHROPIC_BASE_URL + the LocalProxyAuthPlaceholder.
type claudeCompleter struct {
	cliPath    string
	authToken  string
	oauthToken string
	model      string // model id passed as --model; empty = CLI default (ADR 061)
	baseURL    string // translation-proxy URL for local entries; empty = cloud mode
	cmdFactory claudeCommandCreator
}

// Compile-time assertion: claudeCompleter satisfies the Completer interface.
var _ Completer = (*claudeCompleter)(nil)

// newClaudeCompleter builds a claudeCompleter for a Claude-harness registry entry.
// For local translation-proxy entries (empty SecretRef and non-empty Endpoint), it
// configures baseURL and uses placeholder auth without consulting the secret source.
// For synthesized default entries (empty SecretRef and empty Endpoint) and cloud entries
// (non-empty SecretRef), it resolves credentials through src.ProviderToken(), returning
// ErrClaudeSecretNotFound if neither API key nor OAuth token is found.
func newClaudeCompleter(entry registry.RegistryEntry, src secrets.SecretSource) (*claudeCompleter, error) {
	c := &claudeCompleter{
		cliPath:    "claude",
		model:      strings.TrimSpace(entry.ModelID),
		cmdFactory: exec.CommandContext,
	}
	if strings.TrimSpace(entry.SecretRef) == "" && strings.TrimSpace(entry.Endpoint) != "" {
		// Local entry: no cloud auth; route through the translation proxy.
		c.baseURL = entry.Endpoint
		return c, nil
	}

	// Cloud entry or synthesized claude-default (SecretRef == "" && Endpoint == ""):
	// resolve credentials from the secret source.
	c.authToken, c.oauthToken = src.ProviderToken()
	if strings.TrimSpace(c.authToken) == "" && strings.TrimSpace(c.oauthToken) == "" {
		return nil, fmt.Errorf("%w: entry %q requires ANTHROPIC_API_KEY, CLAUDE_CODE_OAUTH_TOKEN, or ~/.claude/.credentials.json", ErrClaudeSecretNotFound, entry.ID)
	}
	return c, nil
}

// Complete runs `claude -p <prompt>` and returns the trimmed stdout. No worktree,
// no tools, no verification gate, no branch (the Completer contract: ADR 053).
func (c *claudeCompleter) Complete(ctx context.Context, _ registry.RegistryEntry, prompt string) (string, error) {
	runDir, err := os.MkdirTemp("", "agent-builder-claude-completer-*")
	if err != nil {
		return "", fmt.Errorf("completer: create Claude CLI temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(runDir) }()

	args := []string{"-p", prompt}
	if c.model != "" {
		args = append(args, "--model", c.model)
	}
	cmd := c.cmdFactory(ctx, c.cliPath, args...)
	cmd.Dir = runDir
	// Merge auth/HOME onto the command's existing env (os.Environ() in production; a
	// test-injected env when the cmdFactory is stubbed) so the base is preserved.
	base := cmd.Env
	if base == nil {
		base = os.Environ()
	}
	cmd.Env = claudeEnv(base, c.authToken, c.oauthToken, c.baseURL, runDir)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("completer: Claude CLI %q failed: %w: %s",
			c.cliPath, err, sanitizeCLIOutput(stdout.String(), stderr.String(), c.authToken, c.oauthToken))
	}

	return strings.TrimSpace(stdout.String()), nil
}
