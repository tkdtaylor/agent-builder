// Package executor contains concrete implementations of the supervisor.Executor seam.
// This file adds the non-agentic Completer seam and its ollama-native concrete.
// See ADR 053 §1/§2 for the design rationale.
package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tkdtaylor/agent-builder/internal/executor/ollamaclient"
	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/secrets"
)

// ErrSingleShotUnsupported is the typed sentinel returned by CompleterForEntry when
// the entry's harness does not yet support non-agentic single-shot completion.
// Callers can test for it with errors.Is; the error message names the offending harness.
var ErrSingleShotUnsupported = errors.New("single-shot completion not yet supported")

// Completer sends ONE prompt to the model behind a registry entry and returns the
// raw text: the non-agentic counterpart to supervisor.Executor.Run.
// No worktree, no tools, no verification gate, no branch.
type Completer interface {
	Complete(ctx context.Context, entry registry.RegistryEntry, prompt string) (string, error)
}

// ollamaCompleter is the ollama-native implementation of Completer.
// It wraps the Chatter seam with a single non-streaming, tool-free round-trip.
type ollamaCompleter struct {
	chatter Chatter
}

// Compile-time assertion: ollamaCompleter satisfies the Completer interface.
var _ Completer = (*ollamaCompleter)(nil)

// Complete implements Completer. It sends a single user message to the ollama model
// identified by entry and returns the raw response text.
// The caller's context is threaded into Chat so a hung model cannot wedge the caller.
func (c *ollamaCompleter) Complete(ctx context.Context, entry registry.RegistryEntry, prompt string) (string, error) {
	req := ollamaclient.ChatRequest{
		Model: entry.ModelID,
		Messages: []ollamaclient.Message{
			{
				Role:    "user",
				Content: prompt,
			},
		},
		Tools:  nil,
		Stream: false,
	}

	resp, err := c.chatter.Chat(ctx, req)
	if err != nil {
		return "", fmt.Errorf("completer: chat: %w", err)
	}

	return resp.Message.Content, nil
}

// SupportsCompleter reports whether harness supports non-agentic single-shot
// completion via CompleterForEntry.
func SupportsCompleter(harness registry.HarnessDriver) bool {
	switch harness {
	case registry.HarnessOllamaNative, registry.HarnessClaudeCLI, registry.HarnessAntigravityCLI:
		return true
	default:
		return false
	}
}

// CompleterForEntry returns the single-shot Completer for the entry's harness.
// It dispatches on entry.Harness:
//   - HarnessOllamaNative / HarnessClaudeCLI / HarnessAntigravityCLI -> supported completer.
//   - HarnessCodexCLI / HarnessGeminiCLI / unknown harness -> fail-closed with
//     a typed ErrSingleShotUnsupported error (never silently wrong: ADR 053 §2).
func CompleterForEntry(entry registry.RegistryEntry) (Completer, error) {
	switch entry.Harness {
	case registry.HarnessOllamaNative:
		if strings.TrimSpace(entry.Endpoint) == "" {
			return nil, fmt.Errorf("completer: ollama entry %q: blank endpoint", entry.ID)
		}
		if strings.TrimSpace(entry.ModelID) == "" {
			return nil, fmt.Errorf("completer: ollama entry %q: blank model ID", entry.ID)
		}
		client, err := ollamaclient.NewClient(entry.Endpoint)
		if err != nil {
			return nil, fmt.Errorf("completer: create ollama client: %w", err)
		}
		return &ollamaCompleter{chatter: client}, nil

	case registry.HarnessClaudeCLI:
		// ADR 059: Claude single-shot via `claude -p`. Credentials come from the chained
		// (env -> disk) secret source (cloud or synthesized default) or the translation-proxy
		// endpoint (local entry).
		// ADR 033: env token preferred; disk OAuth fallback when env empty (REQ-143-03).
		// For cloud entries (non-empty SecretRef) and synthesized claude-default entries
		// (empty SecretRef and Endpoint), the chained source resolves auth by reading env
		// first, then falling back to ~/.claude/.credentials.json on-disk login when env
		// tokens are absent. For local entries (empty SecretRef and non-empty Endpoint),
		// disk fallback is safe since the chained source is never consulted: newClaudeCompleter
		// sets BaseURL for local mode and auth resolution is skipped.
		envSrc := secrets.NewEnvSecretSource()
		diskSrc := secrets.NewDiskOAuthSecretSource()
		chainedSrc := secrets.NewChainedSecretSource(envSrc, diskSrc)
		c, err := newClaudeCompleter(entry, chainedSrc)
		if err != nil {
			return nil, err
		}
		return c, nil

	case registry.HarnessAntigravityCLI:
		// ADR 059: agy single-shot via `agy --print`. Subscription/OAuth (~/.antigravity).
		return newAntigravityCompleter(entry), nil

	case registry.HarnessCodexCLI:
		return nil, fmt.Errorf("harness %q single-shot completion not yet supported: %w",
			entry.Harness, ErrSingleShotUnsupported)

	case registry.HarnessGeminiCLI:
		return nil, fmt.Errorf("harness %q single-shot completion not yet supported: %w",
			entry.Harness, ErrSingleShotUnsupported)

	default:
		return nil, fmt.Errorf("harness %q single-shot completion not yet supported: %w",
			entry.Harness, ErrSingleShotUnsupported)
	}
}
