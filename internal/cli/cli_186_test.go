package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCLIProductionGateExecutesScannersBeforeGoSteps_TC_186_01(t *testing.T) {
	// TC-186-01: cli.newProductionGate runs code-scanner (Step 1) and
	// dep-scan (Step 2) before any go toolchain step executes.
	t.Run("code_scanner_failure_blocks_go_execution", func(t *testing.T) {
		worktree := t.TempDir()
		tc186CLIWriteFile(t, filepath.Join(worktree, "go.mod"), "module example.com/cli186\n\ngo 1.26.3\n")
		tc186CLIWriteFile(t, filepath.Join(worktree, "go.sum"), "example.com/dep v1.0.0 h1:abc=\n")

		binDir := t.TempDir()
		goMarker := filepath.Join(t.TempDir(), "cli-go-invoked")

		tc186CLIWriteExecutable(t, filepath.Join(binDir, "code-scanner"), "#!/bin/sh\nprintf 'backdoor found\\n' >&2\nexit 1\n")
		tc186CLIWriteExecutable(t, filepath.Join(binDir, "dep-scan"), "#!/bin/sh\nexit 0\n")
		for _, tool := range []string{"go", "gofmt", "golangci-lint"} {
			tc186CLIWriteExecutable(t, filepath.Join(binDir, tool), "#!/bin/sh\nprintf 'ran' > "+tc186CLIShellQuote(goMarker)+"\nexit 0\n")
		}
		t.Setenv("PATH", binDir)

		verifier := newProductionGate()
		verdict := verifier.Verify(worktree)
		if verdict.OK {
			t.Fatal("TC-186-01 Verify().OK = true, want false when code-scanner fails")
		}
		if len(verdict.Results) != 1 || verdict.Results[0].Name != "code-scanner" || verdict.Results[0].OK {
			t.Fatalf("TC-186-01 Results = %#v, want single failing code-scanner step", verdict.Results)
		}
		if _, statErr := os.Stat(goMarker); !os.IsNotExist(statErr) {
			t.Fatalf("TC-186-01 go binary ran despite code-scanner failure (stat err = %v)", statErr)
		}
	})

	t.Run("dep_scan_is_step_2_and_blocks_go_on_failure", func(t *testing.T) {
		worktree := t.TempDir()
		tc186CLIWriteFile(t, filepath.Join(worktree, "go.mod"), "module example.com/cli186\n\ngo 1.26.3\n")
		tc186CLIWriteFile(t, filepath.Join(worktree, "go.sum"), "example.com/dep v1.0.0 h1:abc=\n")

		binDir := t.TempDir()
		goMarker := filepath.Join(t.TempDir(), "cli-go-invoked")

		tc186CLIWriteExecutable(t, filepath.Join(binDir, "code-scanner"), "#!/bin/sh\nexit 0\n")
		tc186CLIWriteExecutable(t, filepath.Join(binDir, "dep-scan"), "#!/bin/sh\nprintf 'CVE-2026-1861 CRITICAL\\n' >&2\nexit 1\n")
		for _, tool := range []string{"go", "gofmt", "golangci-lint"} {
			tc186CLIWriteExecutable(t, filepath.Join(binDir, tool), "#!/bin/sh\nprintf 'ran' > "+tc186CLIShellQuote(goMarker)+"\nexit 0\n")
		}
		t.Setenv("PATH", binDir)

		var stdout bytes.Buffer
		var stderr bytes.Buffer
		code := Main(Config{
			Args:   []string{"verify", worktree},
			Stdout: &stdout,
			Stderr: &stderr,
		})
		if code != ExitGeneric {
			t.Fatalf("TC-186-01 cli verify exit = %d, want %d; stdout=%q stderr=%q", code, ExitGeneric, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "PASS code-scanner") || !strings.Contains(stdout.String(), "FAIL dep-scan") {
			t.Fatalf("TC-186-01 stdout = %q, want PASS code-scanner then FAIL dep-scan", stdout.String())
		}
		if _, statErr := os.Stat(goMarker); !os.IsNotExist(statErr) {
			t.Fatalf("TC-186-01 go binary ran despite dep-scan failure (stat err = %v)", statErr)
		}
	})

	t.Run("full_step_order", func(t *testing.T) {
		worktree := t.TempDir()
		tc186CLIWriteFile(t, filepath.Join(worktree, "go.mod"), "module example.com/cli186\n\ngo 1.26.3\n")
		tc186CLIWriteFile(t, filepath.Join(worktree, "go.sum"), "example.com/dep v1.0.0 h1:abc=\n")

		binDir := t.TempDir()
		for _, tool := range []string{"code-scanner", "dep-scan", "gofmt", "go", "golangci-lint"} {
			tc186CLIWriteExecutable(t, filepath.Join(binDir, tool), "#!/bin/sh\nexit 0\n")
		}
		t.Setenv("PATH", binDir)

		verdict := newProductionGate().Verify(worktree)
		if !verdict.OK {
			t.Fatalf("TC-186-01 Verify().OK = false, want true; results = %#v", verdict.Results)
		}
		got := make([]string, 0, len(verdict.Results))
		for _, r := range verdict.Results {
			got = append(got, r.Name)
		}
		want := []string{
			"code-scanner",
			"dep-scan",
			"gofmt -l .",
			"go build ./...",
			"go vet ./...",
			"go test ./...",
			"golangci-lint run",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("TC-186-01 cli step order = %v, want %v", got, want)
		}
	})
}

func tc186CLIWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func tc186CLIWriteExecutable(t *testing.T, path, script string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write executable %s: %v", path, err)
	}
}

func tc186CLIShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
