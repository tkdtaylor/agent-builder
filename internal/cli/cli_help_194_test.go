package cli

import (
	"bytes"
	"strings"
	"testing"
)

// TC-194-06: CLI --help lists daemon, ask -h/--help exits 0 on Stdout with empty
// Stderr, and orchestrate -h names live LLMPlanner brains without stale claims.
func TestTC194_06_CLIHelpDaemonAskAndOrchestrateUsage(t *testing.T) {
	t.Run("top_level_help_lists_daemon_in_synopsis_and_subcommands", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := Main(Config{Args: []string{"--help"}, Stdout: &stdout, Stderr: &stderr})
		if code != ExitOK {
			t.Fatalf("TC-194-06: --help exit = %d, want ExitOK (0); stderr=%q", code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("TC-194-06: --help stderr = %q, want empty", stderr.String())
		}
		out := stdout.String()
		if !strings.Contains(out, "agent-builder daemon") {
			t.Errorf("TC-194-06: --help synopsis missing 'agent-builder daemon':\n%s", out)
		}
		subIdx := strings.Index(out, "Subcommands:")
		if subIdx < 0 || !strings.Contains(out[subIdx:], "\n  daemon ") {
			t.Errorf("TC-194-06: --help Subcommands section missing 'daemon' entry:\n%s", out)
		}
	})

	t.Run("ask_help_flags_exit_zero_on_stdout_with_empty_stderr", func(t *testing.T) {
		for _, flagArg := range []string{"-h", "--help"} {
			t.Run(flagArg, func(t *testing.T) {
				var stdout, stderr bytes.Buffer
				code := Main(Config{Args: []string{"ask", flagArg}, Stdout: &stdout, Stderr: &stderr})
				if code != ExitOK {
					t.Fatalf("TC-194-06: ask %s exit = %d, want ExitOK (0); stderr=%q", flagArg, code, stderr.String())
				}
				if stderr.Len() != 0 {
					t.Errorf("TC-194-06: ask %s stderr = %q, want empty", flagArg, stderr.String())
				}
				if !strings.Contains(stdout.String(), "agent-builder ask") || !strings.Contains(stdout.String(), "--entry") {
					t.Errorf("TC-194-06: ask %s stdout = %q, want ask usage synopsis", flagArg, stdout.String())
				}
			})
		}
	})

	t.Run("orchestrate_help_lists_live_brains_without_stale_cloud_claim", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := Main(Config{Args: []string{"orchestrate", "-h"}, Stdout: &stdout, Stderr: &stderr})
		if code != ExitOK {
			t.Fatalf("TC-194-06: orchestrate -h exit = %d, want ExitOK (0); stderr=%q", code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("TC-194-06: orchestrate -h stderr = %q, want empty", stderr.String())
		}
		out := stdout.String()
		for _, brain := range []string{"ollama-native", "claude-cli", "antigravity-cli"} {
			if !strings.Contains(out, brain) {
				t.Errorf("TC-194-06: orchestrate -h stdout missing live brain %q:\n%s", brain, out)
			}
		}
		if strings.Contains(out, "cloud harnesses fail closed") {
			t.Errorf("TC-194-06: orchestrate -h still contains stale 'cloud harnesses fail closed' claim:\n%s", out)
		}
	})
}
