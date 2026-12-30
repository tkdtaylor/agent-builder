package registry

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

// clearRegistryEnv unsets all AGENT_BUILDER_REGISTRY_* variables in the process
// environment for the duration of t and restores them on cleanup.
func clearRegistryEnv(t *testing.T) {
	t.Helper()
	saved := make(map[string]string)
	for _, kv := range os.Environ() {
		key, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(key, "AGENT_BUILDER_REGISTRY_") {
			saved[key] = val
			_ = os.Unsetenv(key)
		}
	}
	t.Cleanup(func() {
		for _, kv := range os.Environ() {
			key, _, ok := strings.Cut(kv, "=")
			if ok && strings.HasPrefix(key, "AGENT_BUILDER_REGISTRY_") {
				_ = os.Unsetenv(key)
			}
		}
		for k, v := range saved {
			_ = os.Setenv(k, v)
		}
	})
}

// TC-195-01: registry.LoadFromEnv deterministic custom entry discovery,
// _HARNESS parsing, and strict ENABLED booleans.
func TestTC195_01_LoadFromEnvCustomEntriesHarnessAndStrictBooleans(t *testing.T) {
	t.Run("deterministic sorted discovery and falsy skips across 20 calls", func(t *testing.T) {
		clearRegistryEnv(t)

		// Custom entry: custom-local (ollama-native)
		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_LOCAL_ENABLED", "true")
		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_LOCAL_HARNESS", "ollama-native")
		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_LOCAL_ENDPOINT", "http://localhost:11434")
		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_LOCAL_MODEL", "qwen3:8b")
		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_LOCAL_CAPABILITY_TIER", "1")
		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_LOCAL_COST_WEIGHT", "1")

		// Custom entry: zeta (antigravity-cli)
		t.Setenv("AGENT_BUILDER_REGISTRY_ZETA_ENABLED", "yes")
		t.Setenv("AGENT_BUILDER_REGISTRY_ZETA_HARNESS", "antigravity-cli")
		t.Setenv("AGENT_BUILDER_REGISTRY_ZETA_ENDPOINT", "https://agy.google.com")
		t.Setenv("AGENT_BUILDER_REGISTRY_ZETA_MODEL", "Gemini 3 Pro (High)")
		t.Setenv("AGENT_BUILDER_REGISTRY_ZETA_CAPABILITY_TIER", "3")
		t.Setenv("AGENT_BUILDER_REGISTRY_ZETA_COST_WEIGHT", "8")

		// Custom entry: alpha (claude-cli cloud entry)
		t.Setenv("AGENT_BUILDER_REGISTRY_ALPHA_ENABLED", "1")
		t.Setenv("AGENT_BUILDER_REGISTRY_ALPHA_HARNESS", "claude-cli")
		t.Setenv("AGENT_BUILDER_REGISTRY_ALPHA_ENDPOINT", "https://api.anthropic.com")
		t.Setenv("AGENT_BUILDER_REGISTRY_ALPHA_SECRET_REF", "claude-alpha-key")
		t.Setenv("AGENT_BUILDER_REGISTRY_ALPHA_MODEL", "claude-sonnet-5")
		t.Setenv("AGENT_BUILDER_REGISTRY_ALPHA_CAPABILITY_TIER", "2")
		t.Setenv("AGENT_BUILDER_REGISTRY_ALPHA_COST_WEIGHT", "5")

		// Falsy ENABLED values must be skipped without requiring other fields.
		t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_ENABLED", "0")
		t.Setenv("AGENT_BUILDER_REGISTRY_CLAUDE_HAIKU_ENABLED", "no")
		t.Setenv("AGENT_BUILDER_REGISTRY_CLAUDE_OPUS_ENABLED", "off")
		t.Setenv("AGENT_BUILDER_REGISTRY_LOCAL_ENABLED", "false")

		wantIDs := []string{"alpha", "custom-local", "zeta"}
		for iter := 0; iter < 20; iter++ {
			entries, err := LoadFromEnv()
			if err != nil {
				t.Fatalf("TC-195-01 call %d LoadFromEnv() failed: %v", iter, err)
			}
			gotIDs := make([]string, len(entries))
			for i, e := range entries {
				gotIDs[i] = e.ID
			}
			if !reflect.DeepEqual(gotIDs, wantIDs) {
				t.Fatalf("TC-195-01 call %d entry order = %v, want %v", iter, gotIDs, wantIDs)
			}
			if entries[1].ID != "custom-local" || entries[1].Harness != HarnessOllamaNative {
				t.Fatalf("TC-195-01 custom-local = %+v, want Harness=%q", entries[1], HarnessOllamaNative)
			}
			if entries[0].Harness != HarnessClaudeCLI || entries[2].Harness != HarnessAntigravityCLI {
				t.Fatalf("TC-195-01 unexpected harnesses: alpha=%q zeta=%q", entries[0].Harness, entries[2].Harness)
			}
		}
	})

	t.Run("unknown _HARNESS returns descriptive error", func(t *testing.T) {
		clearRegistryEnv(t)

		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_BAD_ENABLED", "on")
		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_BAD_HARNESS", "not-a-valid-harness")
		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_BAD_ENDPOINT", "http://localhost:11434")
		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_BAD_MODEL", "qwen3:8b")
		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_BAD_CAPABILITY_TIER", "1")
		t.Setenv("AGENT_BUILDER_REGISTRY_CUSTOM_BAD_COST_WEIGHT", "1")

		_, err := LoadFromEnv()
		if err == nil {
			t.Fatal("TC-195-01 expected error for unknown _HARNESS, got nil")
		}
		if !strings.Contains(err.Error(), "AGENT_BUILDER_REGISTRY_CUSTOM_BAD_HARNESS") || !strings.Contains(err.Error(), "not-a-valid-harness") {
			t.Fatalf("TC-195-01 error = %q, want harness variable and value named", err.Error())
		}
	})

	t.Run("custom entry missing _HARNESS returns descriptive error", func(t *testing.T) {
		clearRegistryEnv(t)

		t.Setenv("AGENT_BUILDER_REGISTRY_MY_CUSTOM_ENABLED", "true")
		t.Setenv("AGENT_BUILDER_REGISTRY_MY_CUSTOM_ENDPOINT", "http://localhost:11434")
		t.Setenv("AGENT_BUILDER_REGISTRY_MY_CUSTOM_MODEL", "qwen3:8b")
		t.Setenv("AGENT_BUILDER_REGISTRY_MY_CUSTOM_CAPABILITY_TIER", "1")
		t.Setenv("AGENT_BUILDER_REGISTRY_MY_CUSTOM_COST_WEIGHT", "1")

		_, err := LoadFromEnv()
		if err == nil {
			t.Fatal("TC-195-01 expected error for custom entry without _HARNESS, got nil")
		}
		if !strings.Contains(err.Error(), "AGENT_BUILDER_REGISTRY_MY_CUSTOM_HARNESS") {
			t.Fatalf("TC-195-01 error = %q, want missing HARNESS variable named", err.Error())
		}
	})

	t.Run("invalid ENABLED boolean returns descriptive error", func(t *testing.T) {
		clearRegistryEnv(t)

		t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_ENABLED", "maybe")
		_, err := LoadFromEnv()
		if err == nil {
			t.Fatal("TC-195-01 expected error for invalid ENABLED value, got nil")
		}
		if !strings.Contains(err.Error(), "AGENT_BUILDER_REGISTRY_CODEX_ENABLED") {
			t.Fatalf("TC-195-01 error = %q, want AGENT_BUILDER_REGISTRY_CODEX_ENABLED named", err.Error())
		}
	})
}

// TC-195-02: registry.LoadFromEnv rejects negative tiers/costs/budgets and
// BUDGET_LIMIT > 0 without positive BUDGET_WINDOW.
func TestTC195_02_LoadFromEnvRejectsNegativeValuesAndZeroWindowBudgets(t *testing.T) {
	baseEnv := func(t *testing.T) {
		t.Helper()
		clearRegistryEnv(t)
		t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_ENABLED", "true")
		t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_ENDPOINT", "https://api.openai.com/v1")
		t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_SECRET_REF", "openai-key")
		t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_MODEL", "gpt-5-codex")
		t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_CAPABILITY_TIER", "2")
		t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_COST_WEIGHT", "5")
	}

	cases := []struct {
		name    string
		mutate  func(t *testing.T)
		wantVar string
	}{
		{
			name: "negative CAPABILITY_TIER",
			mutate: func(t *testing.T) {
				t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_CAPABILITY_TIER", "-1")
			},
			wantVar: "AGENT_BUILDER_REGISTRY_CODEX_CAPABILITY_TIER",
		},
		{
			name: "negative COST_WEIGHT",
			mutate: func(t *testing.T) {
				t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_COST_WEIGHT", "-2")
			},
			wantVar: "AGENT_BUILDER_REGISTRY_CODEX_COST_WEIGHT",
		},
		{
			name: "negative BUDGET_LIMIT",
			mutate: func(t *testing.T) {
				t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_BUDGET_LIMIT", "-5")
				t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_BUDGET_WINDOW", "1h")
			},
			wantVar: "AGENT_BUILDER_REGISTRY_CODEX_BUDGET_LIMIT",
		},
		{
			name: "negative BUDGET_WINDOW",
			mutate: func(t *testing.T) {
				t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_BUDGET_WINDOW", "-1m")
			},
			wantVar: "AGENT_BUILDER_REGISTRY_CODEX_BUDGET_WINDOW",
		},
		{
			name: "positive BUDGET_LIMIT with BUDGET_WINDOW unset",
			mutate: func(t *testing.T) {
				t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_BUDGET_LIMIT", "10")
			},
			wantVar: "AGENT_BUILDER_REGISTRY_CODEX_BUDGET_WINDOW",
		},
		{
			name: "positive BUDGET_LIMIT with BUDGET_WINDOW 0s",
			mutate: func(t *testing.T) {
				t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_BUDGET_LIMIT", "10")
				t.Setenv("AGENT_BUILDER_REGISTRY_CODEX_BUDGET_WINDOW", "0s")
			},
			wantVar: "AGENT_BUILDER_REGISTRY_CODEX_BUDGET_WINDOW",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			baseEnv(t)
			tc.mutate(t)

			entries, err := LoadFromEnv()
			if err == nil {
				t.Fatalf("TC-195-02 (%s): expected validation error, got entries=%+v", tc.name, entries)
			}
			if !strings.Contains(err.Error(), tc.wantVar) {
				t.Fatalf("TC-195-02 (%s): error %q does not name invalid variable %q", tc.name, err.Error(), tc.wantVar)
			}
		})
	}
}
