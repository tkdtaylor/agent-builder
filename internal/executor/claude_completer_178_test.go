package executor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/secrets"
)

// panicSecretSource panics if ProviderToken is called.
type panicSecretSource struct{}

func (p *panicSecretSource) ProviderToken() (string, string) {
	panic("ProviderToken should not be called")
}
func (p *panicSecretSource) PublisherTokens() (string, string)         { return "", "" }
func (p *panicSecretSource) NamedProviderToken(string) (string, error) { return "", nil }

// TC-178-01: Synthetic claude-default entry (SecretRef: "", Endpoint: "") resolves ProviderToken().
func TestTC178_01_SyntheticClaudeDefaultResolvesProviderToken(t *testing.T) {
	entry := registry.RegistryEntry{
		ID:        "claude-default",
		Harness:   registry.HarnessClaudeCLI,
		SecretRef: "",
		Endpoint:  "",
	}

	t.Run("resolves OAuth token from environment and omits base URL", func(t *testing.T) {
		t.Setenv(secrets.EnvClaudeCodeOAuthToken, "oauth-tok-178")
		t.Setenv(secrets.EnvAnthropicAPIKey, "")
		t.Setenv("HOME", t.TempDir())

		comp, err := CompleterForEntry(entry)
		if err != nil {
			t.Fatalf("CompleterForEntry failed: %v", err)
		}
		if comp == nil {
			t.Fatal("CompleterForEntry returned nil completer")
		}

		cc, ok := comp.(*claudeCompleter)
		if !ok {
			t.Fatalf("unexpected completer type: %T", comp)
		}

		cap := &capturedCmd{}
		cc.cmdFactory = stubClaudeCompleterFactory(t, "ok", 0, cap)

		if _, err := cc.Complete(context.Background(), entry, "hello"); err != nil {
			t.Fatalf("Complete failed: %v", err)
		}

		env := cap.get().Env
		if !envContains(env, ClaudeCLIOAuthEnv+"=oauth-tok-178") {
			t.Errorf("child env missing %s=oauth-tok-178; env=%v", ClaudeCLIOAuthEnv, env)
		}
		for _, e := range env {
			if strings.HasPrefix(e, ClaudeCLIBaseURLEnv+"=") {
				t.Errorf("child env unexpectedly set %s: %q", ClaudeCLIBaseURLEnv, e)
			}
			if strings.HasPrefix(e, ClaudeCLIAuthTokenEnv+"=") {
				t.Errorf("child env unexpectedly set %s: %q", ClaudeCLIAuthTokenEnv, e)
			}
		}
	})

	t.Run("errors wrapping ErrClaudeSecretNotFound when credentials absent", func(t *testing.T) {
		t.Setenv(secrets.EnvClaudeCodeOAuthToken, "")
		t.Setenv(secrets.EnvAnthropicAPIKey, "")
		t.Setenv("HOME", t.TempDir())

		comp, err := CompleterForEntry(entry)
		if err == nil {
			t.Fatalf("CompleterForEntry succeeded unexpectedly: %v", comp)
		}
		if !errors.Is(err, ErrClaudeSecretNotFound) {
			t.Fatalf("error %v does not wrap ErrClaudeSecretNotFound", err)
		}
	})

	t.Run("direct newClaudeCompleter invocation checks secret source", func(t *testing.T) {
		// Valid credentials
		c, err := newClaudeCompleter(entry, &fakeClaudeSecretSource{oauthToken: "oauth-tok-178"})
		if err != nil {
			t.Fatalf("newClaudeCompleter error = %v, want nil", err)
		}
		if c.oauthToken != "oauth-tok-178" {
			t.Errorf("oauthToken = %q, want \"oauth-tok-178\"", c.oauthToken)
		}

		// Missing credentials
		_, err = newClaudeCompleter(entry, &fakeClaudeSecretSource{})
		if err == nil {
			t.Fatal("expected error for empty secret source")
		}
		if !errors.Is(err, ErrClaudeSecretNotFound) {
			t.Fatalf("error %v does not wrap ErrClaudeSecretNotFound", err)
		}
	})
}

// TC-178-02: Local proxy entry (SecretRef: "", Endpoint: "http://localhost:4000") preserves proxy path.
func TestTC178_02_LocalProxyEntryPreservesProxyPath(t *testing.T) {
	entry := registry.RegistryEntry{
		ID:        "local-qwen",
		Harness:   registry.HarnessClaudeCLI,
		SecretRef: "",
		Endpoint:  "http://localhost:4000",
	}

	t.Run("completer live construction preserves proxy endpoint and placeholder auth", func(t *testing.T) {
		t.Setenv(secrets.EnvClaudeCodeOAuthToken, "")
		t.Setenv(secrets.EnvAnthropicAPIKey, "")
		t.Setenv("HOME", t.TempDir())

		comp, err := CompleterForEntry(entry)
		if err != nil {
			t.Fatalf("CompleterForEntry failed: %v", err)
		}
		if comp == nil {
			t.Fatal("CompleterForEntry returned nil completer")
		}

		cc, ok := comp.(*claudeCompleter)
		if !ok {
			t.Fatalf("unexpected completer type: %T", comp)
		}

		cap := &capturedCmd{}
		cc.cmdFactory = stubClaudeCompleterFactory(t, "ok", 0, cap)

		if _, err := cc.Complete(context.Background(), entry, "hello"); err != nil {
			t.Fatalf("Complete failed: %v", err)
		}

		env := cap.get().Env
		if !envContains(env, ClaudeCLIBaseURLEnv+"=http://localhost:4000") {
			t.Errorf("child env missing %s=http://localhost:4000; env=%v", ClaudeCLIBaseURLEnv, env)
		}
		if !envContains(env, ClaudeCLIAuthTokenEnv+"="+LocalProxyAuthPlaceholder) {
			t.Errorf("child env missing %s=%s; env=%v", ClaudeCLIAuthTokenEnv, LocalProxyAuthPlaceholder, env)
		}
		for _, e := range env {
			if strings.HasPrefix(e, ClaudeCLIOAuthEnv+"=") {
				t.Errorf("child env unexpectedly set %s: %q", ClaudeCLIOAuthEnv, e)
			}
			if strings.HasPrefix(e, ClaudeCLIAuthEnv+"=") {
				t.Errorf("child env unexpectedly set %s: %q", ClaudeCLIAuthEnv, e)
			}
		}
	})

	t.Run("never consults secret source", func(t *testing.T) {
		c, err := newClaudeCompleter(entry, &panicSecretSource{})
		if err != nil {
			t.Fatalf("newClaudeCompleter error = %v", err)
		}
		if c.baseURL != "http://localhost:4000" {
			t.Errorf("baseURL = %q, want \"http://localhost:4000\"", c.baseURL)
		}
	})
}
