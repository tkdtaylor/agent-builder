package e2e_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TC-197-03: spec-coverage-check.py discovers TC markers across internal/, cmd/,
// examples/, and scripts/tests/; l6-preflight.sh and l6-probe.sh succeed without
// retired srt or gods binaries and honor CLAUDE_CODE_OAUTH_TOKEN.
func TestTC197_03_SpecCoverageHookAndL6Scripts(t *testing.T) {
	root := projectRoot(t)

	t.Run("spec_coverage_hook_discovers_go_and_shell_tests", func(t *testing.T) {
		hookScript := filepath.Join(root, ".claude", "scripts", "spec-coverage-check.py")
		proj := t.TempDir()
		if err := os.MkdirAll(filepath.Join(proj, ".git"), 0o755); err != nil {
			t.Fatalf("mkdir .git: %v", err)
		}
		writeFile(t, filepath.Join(proj, "docs", "tasks", "active", "197-hook-fixture.md"), "# Task 197\n")
		writeFile(t, filepath.Join(proj, "docs", "tasks", "test-specs", "197-hook-fixture-test-spec.md"),
			"# Test Spec 197\n\n- TC-197-91\n- TC-197-92\n- TC-197-93\n- TC-197-94\n")
		writeFile(t, filepath.Join(proj, "tests", "unrelated_test.go"), "package tests\n")

		runHook := func() (int, string, string) {
			cmd := exec.Command("python3", hookScript)
			cmd.Dir = proj
			cmd.Env = append(filteredEnv(), "CLAUDE_PROJECT_DIR="+proj)
			cmd.Stdin = strings.NewReader(`{"tool_input":{"command":"git commit -m test"}}`)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			if err == nil {
				return 0, stdout.String(), stderr.String()
			}
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return exitErr.ExitCode(), stdout.String(), stderr.String()
			}
			t.Fatalf("run spec-coverage-check.py: %v", err)
			return -1, "", ""
		}

		code, _, stderr := runHook()
		if code != 2 || !strings.Contains(stderr, "BLOCKED: spec coverage check failed") {
			t.Fatalf("TC-197-03: expected exit 2 BLOCKED when markers missing, got code=%d stderr=%q", code, stderr)
		}

		writeFile(t, filepath.Join(proj, "internal", "demo", "demo_test.go"), "package demo\n// TC-197-91\n")
		writeFile(t, filepath.Join(proj, "cmd", "demo", "main_test.go"), "package main\n// TC-197-92\n")
		writeFile(t, filepath.Join(proj, "examples", "demo", "client_test.go"), "package demo\n// TC-197-93\n")
		writeFile(t, filepath.Join(proj, "scripts", "tests", "probe-test.sh"), "#!/usr/bin/env bash\n# TC-197-94\n")

		code, stdout, stderr := runHook()
		if code != 0 {
			t.Fatalf("TC-197-03: expected exit 0 once markers exist across internal/cmd/examples/scripts, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("l6_preflight_succeeds_without_srt_or_gods", func(t *testing.T) {
		stubDir := t.TempDir()
		for _, tool := range []string{"runsc", "bwrap", "claude", "gh"} {
			p := filepath.Join(stubDir, tool)
			writeFile(t, p, "#!/bin/sh\nexit 0\n")
			chmodExecutable(t, p)
		}
		podmanPath := filepath.Join(stubDir, "podman")
		writeFile(t, podmanPath, "#!/bin/sh\nif [ \"$1\" = \"info\" ]; then echo true; fi\nexit 0\n")
		chmodExecutable(t, podmanPath)

		gitPath := filepath.Join(stubDir, "git")
		writeFile(t, gitPath, "#!/bin/sh\nif [ \"$1\" = \"remote\" ]; then echo 'origin\tgit@github.com:example/repo.git (fetch)'; fi\nexit 0\n")
		chmodExecutable(t, gitPath)

		makePath := filepath.Join(stubDir, "make")
		writeFile(t, makePath, "#!/bin/sh\nexit 0\n")
		chmodExecutable(t, makePath)

		cmd := exec.Command("bash", filepath.Join(root, "scripts", "l6-preflight.sh"))
		cmd.Dir = root
		cmd.Env = append(filteredEnv(), "L6_PREFLIGHT_PATH="+stubDir)
		outBytes, err := cmd.CombinedOutput()
		out := string(outBytes)
		if err != nil {
			t.Fatalf("TC-197-03: l6-preflight.sh failed without srt/gods: %v\n%s", err, out)
		}
		if !strings.HasSuffix(strings.TrimSpace(out), "READY") {
			t.Fatalf("TC-197-03: expected l6-preflight.sh to finish READY, got:\n%s", out)
		}
		if strings.Contains(strings.ToLower(out), "srt") || strings.Contains(strings.ToLower(out), "gods") {
			t.Fatalf("TC-197-03: l6-preflight.sh emitted retired srt/gods row:\n%s", out)
		}

		harnessCmd := exec.Command("bash", filepath.Join(root, "scripts", "tests", "l6-preflight-test.sh"))
		harnessCmd.Dir = root
		harnessCmd.Env = filteredEnv()
		if harnessOut, err := harnessCmd.CombinedOutput(); err != nil {
			t.Fatalf("TC-197-03: l6-preflight-test.sh failed: %v\n%s", err, harnessOut)
		}
	})

	t.Run("l6_probe_honors_oauth_without_srt_or_gods", func(t *testing.T) {
		stubDir := t.TempDir()
		for _, tool := range []string{"runsc", "bwrap", "claude", "gh", "go", "mktemp", "mkdir"} {
			p := filepath.Join(stubDir, tool)
			writeFile(t, p, "#!/bin/sh\nexit 0\n")
			chmodExecutable(t, p)
		}
		podmanPath := filepath.Join(stubDir, "podman")
		writeFile(t, podmanPath, "#!/bin/sh\nif [ \"$1\" = \"info\" ]; then echo true; fi\nexit 0\n")
		chmodExecutable(t, podmanPath)

		gitPath := filepath.Join(stubDir, "git")
		writeFile(t, gitPath, "#!/bin/sh\nif [ \"$1\" = \"remote\" ]; then echo 'origin\tgit@github.com:example/repo.git (fetch)'; fi\nexit 0\n")
		chmodExecutable(t, gitPath)

		evidenceFile := filepath.Join(t.TempDir(), "l6-evidence.txt")
		cmd := exec.Command("bash", filepath.Join(root, "scripts", "l6-probe.sh"), "--dry-run")
		cmd.Dir = root
		cmd.Env = append(filteredEnv(),
			"L6_PROBE_PATH="+stubDir,
			"L6_EVIDENCE_FILE="+evidenceFile,
			"AGENT_BUILDER_PUBLISH_REMOTE=git@github.com:example/repo.git",
			"CLAUDE_CODE_OAUTH_TOKEN=oauth-only-test-token",
		)
		outBytes, err := cmd.CombinedOutput()
		out := string(outBytes)
		if err != nil {
			t.Fatalf("TC-197-03: l6-probe.sh --dry-run failed: %v\n%s", err, out)
		}
		for _, probeID := range []string{"[021]", "[022]", "[028]"} {
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, probeID) && strings.Contains(strings.ToUpper(line), "SKIP") {
					t.Fatalf("TC-197-03: probe %s unexpectedly skipped under OAuth without srt/gods:\n%s", probeID, out)
				}
			}
		}

		evidence := readFile(t, evidenceFile)
		if got := strings.Count(evidence, "DRY-RUN"); got != 10 {
			t.Fatalf("TC-197-03: expected 10 DRY-RUN rows in evidence file, got %d:\n%s", got, evidence)
		}

		harnessCmd := exec.Command("bash", filepath.Join(root, "scripts", "tests", "l6-probe-test.sh"))
		harnessCmd.Dir = root
		harnessCmd.Env = append(filteredEnv(), "CLAUDE_CODE_OAUTH_TOKEN=oauth-only-test-token")
		if harnessOut, err := harnessCmd.CombinedOutput(); err != nil {
			t.Fatalf("TC-197-03: l6-probe-test.sh failed: %v\n%s", err, harnessOut)
		}
	})
}
