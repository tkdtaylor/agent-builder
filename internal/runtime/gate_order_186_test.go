package runtime

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/gate"
)

func TestProductionGateExecutesScannersBeforeGoSteps_TC_186_01(t *testing.T) {
	// TC-186-01: runtime.newProductionGate runs code-scanner (Step 1) and
	// dep-scan (Step 2) before any gofmt, go build, go vet, go test, or
	// golangci-lint step executes.
	t.Run("code_scanner_failure_blocks_dep_scan_and_go", func(t *testing.T) {
		worktree := t.TempDir()
		tc186WriteFile(t, filepath.Join(worktree, "go.mod"), "module example.com/tc186\n\ngo 1.26.3\n")
		tc186WriteFile(t, filepath.Join(worktree, "go.sum"), "example.com/dep v1.0.0 h1:abc=\n")

		binDir := t.TempDir()
		goMarker := filepath.Join(t.TempDir(), "go-invoked")
		depMarker := filepath.Join(t.TempDir(), "depscan-invoked")

		tc186WriteExecutable(t, filepath.Join(binDir, "code-scanner"), "#!/bin/sh\nprintf 'malware signature matched\\n' >&2\nexit 1\n")
		tc186WriteExecutable(t, filepath.Join(binDir, "dep-scan"), "#!/bin/sh\nprintf 'ran' > "+tc186ShellQuote(depMarker)+"\nexit 0\n")
		for _, tool := range []string{"go", "gofmt", "golangci-lint"} {
			tc186WriteExecutable(t, filepath.Join(binDir, tool), "#!/bin/sh\nprintf 'ran' > "+tc186ShellQuote(goMarker)+"\nexit 0\n")
		}
		t.Setenv("PATH", binDir)

		g, err := newProductionGate()
		if err != nil {
			t.Fatalf("TC-186-01 newProductionGate() error = %v", err)
		}

		verdict := g.Verify(worktree)
		if verdict.OK {
			t.Fatal("TC-186-01 Verify().OK = true, want false when code-scanner fails")
		}
		if len(verdict.Results) != 1 {
			t.Fatalf("TC-186-01 len(Results) = %d, want 1; results = %#v", len(verdict.Results), verdict.Results)
		}
		if verdict.Results[0].Name != "code-scanner" || verdict.Results[0].OK {
			t.Fatalf("TC-186-01 step 1 = %#v, want failing code-scanner", verdict.Results[0])
		}
		if !strings.Contains(verdict.Results[0].Output, "malware signature matched") {
			t.Fatalf("TC-186-01 code-scanner output = %q, want scanner diagnostic", verdict.Results[0].Output)
		}
		if _, statErr := os.Stat(depMarker); !os.IsNotExist(statErr) {
			t.Fatalf("TC-186-01 dep-scan ran after code-scanner failed (stat err = %v)", statErr)
		}
		if _, statErr := os.Stat(goMarker); !os.IsNotExist(statErr) {
			t.Fatalf("TC-186-01 go toolchain ran after code-scanner failed (stat err = %v)", statErr)
		}
	})

	t.Run("dep_scan_is_step_2_and_blocks_go_on_failure", func(t *testing.T) {
		worktree := t.TempDir()
		tc186WriteFile(t, filepath.Join(worktree, "go.mod"), "module example.com/tc186\n\ngo 1.26.3\n")
		tc186WriteFile(t, filepath.Join(worktree, "go.sum"), "example.com/dep v1.0.0 h1:abc=\n")

		binDir := t.TempDir()
		goMarker := filepath.Join(t.TempDir(), "go-invoked")

		tc186WriteExecutable(t, filepath.Join(binDir, "code-scanner"), "#!/bin/sh\nexit 0\n")
		tc186WriteExecutable(t, filepath.Join(binDir, "dep-scan"), "#!/bin/sh\nprintf 'CVE-2026-1860 HIGH\\n' >&2\nexit 1\n")
		for _, tool := range []string{"go", "gofmt", "golangci-lint"} {
			tc186WriteExecutable(t, filepath.Join(binDir, tool), "#!/bin/sh\nprintf 'ran' > "+tc186ShellQuote(goMarker)+"\nexit 0\n")
		}
		t.Setenv("PATH", binDir)

		g, err := newProductionGate()
		if err != nil {
			t.Fatalf("TC-186-01 newProductionGate() error = %v", err)
		}

		verdict := g.Verify(worktree)
		if verdict.OK {
			t.Fatal("TC-186-01 Verify().OK = true, want false when dep-scan fails")
		}
		if len(verdict.Results) != 2 {
			t.Fatalf("TC-186-01 len(Results) = %d, want 2; results = %#v", len(verdict.Results), verdict.Results)
		}
		if verdict.Results[0].Name != "code-scanner" || !verdict.Results[0].OK {
			t.Fatalf("TC-186-01 step 1 = %#v, want passing code-scanner", verdict.Results[0])
		}
		if verdict.Results[1].Name != "dep-scan" || verdict.Results[1].OK {
			t.Fatalf("TC-186-01 step 2 = %#v, want failing dep-scan", verdict.Results[1])
		}
		if _, statErr := os.Stat(goMarker); !os.IsNotExist(statErr) {
			t.Fatalf("TC-186-01 go toolchain ran after dep-scan failed (stat err = %v)", statErr)
		}
	})

	t.Run("full_scanner_first_order_and_blocker_regression_TC_186_08", func(t *testing.T) {
		// TC-186-08: confirm production gate preserves Blocker contract and
		// executes all seven steps in deterministic scanner-first order.
		worktree := t.TempDir()
		tc186WriteFile(t, filepath.Join(worktree, "go.mod"), "module example.com/tc186\n\ngo 1.26.3\n")
		tc186WriteFile(t, filepath.Join(worktree, "go.sum"), "example.com/dep v1.0.0 h1:abc=\n")

		binDir := t.TempDir()
		for _, tool := range []string{"code-scanner", "dep-scan", "gofmt", "go", "golangci-lint"} {
			tc186WriteExecutable(t, filepath.Join(binDir, tool), "#!/bin/sh\nexit 0\n")
		}
		t.Setenv("PATH", binDir)

		g, err := newProductionGate()
		if err != nil {
			t.Fatalf("TC-186-08 newProductionGate() error = %v", err)
		}
		blocker, ok := g.(gate.Blocker)
		if !ok || !blocker.Blocks() {
			t.Fatalf("TC-186-08 production gate %T does not satisfy gate.Blocker", g)
		}

		verdict := g.Verify(worktree)
		if !verdict.OK {
			t.Fatalf("TC-186-08 Verify().OK = false, want true; results = %#v", verdict.Results)
		}

		gotNames := make([]string, 0, len(verdict.Results))
		for _, r := range verdict.Results {
			gotNames = append(gotNames, r.Name)
		}
		wantNames := []string{
			"code-scanner",
			"dep-scan",
			"gofmt -l .",
			"go build ./...",
			"go vet ./...",
			"go test ./...",
			"golangci-lint run",
		}
		if !reflect.DeepEqual(gotNames, wantNames) {
			t.Fatalf("TC-186-01/TC-186-08 step order = %v, want %v", gotNames, wantNames)
		}
	})
}

func tc186WriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func tc186WriteExecutable(t *testing.T, path, script string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write executable %s: %v", path, err)
	}
}

func tc186ShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
