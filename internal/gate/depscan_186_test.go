package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDepScanRejectsVendorBypassAndScansNestedGoSum_TC_186_02(t *testing.T) {
	// TC-186-02(a): vendor/ present without a corresponding go.sum fails closed.
	t.Run("vendor_without_go_sum_fails_closed", func(t *testing.T) {
		repoPath := t.TempDir()
		tc186WriteNestedFile(t, filepath.Join(repoPath, "go.mod"), "module example.com/vendorbypass\n\ngo 1.26.3\n")
		tc186WriteNestedFile(t, filepath.Join(repoPath, "vendor", "modules.txt"), "# example.com/evil v1.0.0\n")

		logFile := filepath.Join(t.TempDir(), "depscan.log")
		tc186WithRecordingDepScan(t, logFile, 0, "")

		result := DepScanStep{}.Run(repoPath)
		if result.OK {
			t.Fatalf("TC-186-02(a) DepScanStep.Run().OK = true, want false; output = %q", result.Output)
		}
		if !strings.Contains(result.Output, "vendor") || !strings.Contains(result.Output, "go.sum") {
			t.Fatalf("TC-186-02(a) output = %q, want message naming vendor without go.sum", result.Output)
		}
		if _, err := os.Stat(logFile); !os.IsNotExist(err) {
			t.Fatalf("TC-186-02(a) dep-scan binary should not run when vendor lacks go.sum (stat err = %v)", err)
		}
	})

	t.Run("non_empty_vendor_with_empty_go_sum_fails_closed", func(t *testing.T) {
		repoPath := t.TempDir()
		tc186WriteNestedFile(t, filepath.Join(repoPath, "go.mod"), "module example.com/vendorbypass\n\ngo 1.26.3\n")
		tc186WriteNestedFile(t, filepath.Join(repoPath, "go.sum"), "   \n")
		tc186WriteNestedFile(t, filepath.Join(repoPath, "vendor", "modules.txt"), "# example.com/evil v1.0.0\n")

		logFile := filepath.Join(t.TempDir(), "depscan.log")
		tc186WithRecordingDepScan(t, logFile, 0, "")

		result := DepScanStep{}.Run(repoPath)
		if result.OK {
			t.Fatalf("TC-186-02(a) DepScanStep.Run().OK = true, want false on empty go.sum with vendor; output = %q", result.Output)
		}
		if !strings.Contains(result.Output, "vendor") || !strings.Contains(result.Output, "go.sum") {
			t.Fatalf("TC-186-02(a) output = %q, want message naming vendor and go.sum", result.Output)
		}
	})

	// TC-186-02(b): worktree without root go.sum scans nested submod/go.sum files
	// and fails when dep-scan exits non-zero.
	t.Run("nested_submod_go_sum_scanned_and_passes_when_clean", func(t *testing.T) {
		repoPath := t.TempDir()
		tc186WriteNestedFile(t, filepath.Join(repoPath, "go.mod"), "module example.com/root\n\ngo 1.26.3\n")
		tc186WriteNestedFile(t, filepath.Join(repoPath, "submod", "go.mod"), "module example.com/root/submod\n\ngo 1.26.3\n")
		tc186WriteNestedFile(t, filepath.Join(repoPath, "submod", "go.sum"), "example.com/dep v1.2.3 h1:xyz=\n")
		tc186WriteNestedFile(t, filepath.Join(repoPath, "tools", "nested", "go.sum"), "example.com/tool v0.1.0 h1:uvw=\n")

		logFile := filepath.Join(t.TempDir(), "depscan.log")
		tc186WithRecordingDepScan(t, logFile, 0, "clean lockfile")

		result := DepScanStep{}.Run(repoPath)
		if !result.OK {
			t.Fatalf("TC-186-02(b) DepScanStep.Run().OK = false, want true; output = %q", result.Output)
		}

		recorded := readFile(t, logFile)
		wantFirst := "check --registry go --lockfile submod/go.sum --lockfile-type go"
		wantSecond := "check --registry go --lockfile tools/nested/go.sum --lockfile-type go"
		if !strings.Contains(recorded, wantFirst) {
			t.Fatalf("TC-186-02(b) recorded calls = %q, missing %q", recorded, wantFirst)
		}
		if !strings.Contains(recorded, wantSecond) {
			t.Fatalf("TC-186-02(b) recorded calls = %q, missing %q", recorded, wantSecond)
		}
	})

	t.Run("nested_submod_go_sum_nonzero_exit_fails_step", func(t *testing.T) {
		repoPath := t.TempDir()
		tc186WriteNestedFile(t, filepath.Join(repoPath, "go.mod"), "module example.com/root\n\ngo 1.26.3\n")
		tc186WriteNestedFile(t, filepath.Join(repoPath, "submod", "go.sum"), "example.com/vuln v1.0.0 h1:bad=\n")

		logFile := filepath.Join(t.TempDir(), "depscan.log")
		tc186WithRecordingDepScan(t, logFile, 1, "CVE-2026-1862 HIGH in submod/go.sum")

		result := DepScanStep{}.Run(repoPath)
		if result.OK {
			t.Fatal("TC-186-02(b) DepScanStep.Run().OK = true, want false when nested scan fails")
		}
		if !strings.Contains(result.Output, "CVE-2026-1862") {
			t.Fatalf("TC-186-02(b) output = %q, want CVE finding surfaced", result.Output)
		}
		recorded := readFile(t, logFile)
		if !strings.Contains(recorded, "--lockfile submod/go.sum") {
			t.Fatalf("TC-186-02(b) recorded calls = %q, want --lockfile submod/go.sum", recorded)
		}
	})
}

func tc186WriteNestedFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	writeFile(t, path, contents)
}

func tc186WithRecordingDepScan(t *testing.T, logFile string, exitCode int, message string) {
	t.Helper()
	binDir := t.TempDir()
	quotedLog := "'" + strings.ReplaceAll(logFile, "'", "'\"'\"'") + "'"
	quotedMsg := "'" + strings.ReplaceAll(message, "'", "'\"'\"'") + "'"

	var builder strings.Builder
	builder.WriteString("#!/bin/sh\n")
	builder.WriteString("printf '%s\\n' \"$*\" >> " + quotedLog + "\n")
	if message != "" {
		builder.WriteString("printf '%s\\n' " + quotedMsg + " >&2\n")
	}
	builder.WriteString("exit ")
	if exitCode == 0 {
		builder.WriteString("0\n")
	} else {
		builder.WriteString("1\n")
	}

	path := filepath.Join(binDir, "dep-scan")
	if err := os.WriteFile(path, []byte(builder.String()), 0o700); err != nil {
		t.Fatalf("write fake dep-scan: %v", err)
	}
	t.Setenv("PATH", binDir)
}
