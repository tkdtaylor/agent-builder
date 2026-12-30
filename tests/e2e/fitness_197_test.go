package e2e_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TC-197-02: Widened F-002 (cmd/agent-builder, internal/cli, internal/runtime,
// internal/gate, internal/recipe) and F-010 (./internal/orchestrator/...) catch
// violations in newly covered directories and sub-packages and pass on the clean tree.
func TestTC197_02_WidenedFitnessGateBlockingAndOrchestratorNoExecutor(t *testing.T) {
	root := projectRoot(t)
	makefilePath := filepath.Join(root, "Makefile")

	t.Run("clean_tree_fitness_passes", func(t *testing.T) {
		cmd := exec.Command("make", "fitness")
		cmd.Dir = root
		cmd.Env = filteredEnv()
		outBytes, err := cmd.CombinedOutput()
		out := string(outBytes)
		if err != nil {
			t.Fatalf("TC-197-02: make fitness failed on clean tree: %v\n%s", err, out)
		}
		for _, want := range []string{
			"PASS fitness-no-docker:",
			"PASS fitness-gate-blocking:",
			"PASS fitness-orchestrator-no-executor:",
			"All fitness checks passed.",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("TC-197-02: make fitness output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("F-002_catches_bypass_in_cli_runtime_and_recipe", func(t *testing.T) {
		seedCleanGateDirs := func(t *testing.T) string {
			t.Helper()
			dir := t.TempDir()
			for _, pkgDir := range []string{
				"cmd/agent-builder",
				"internal/cli",
				"internal/runtime",
				"internal/gate",
				"internal/recipe/subrecipe",
			} {
				writeFile(t, filepath.Join(dir, pkgDir, "clean.go"), "package clean\n\nfunc Ok() {}\n")
			}
			return dir
		}

		// Baseline: clean isolated fixture passes unmodified Makefile rule.
		cleanDir := seedCleanGateDirs(t)
		cleanCmd := exec.Command("make", "-f", makefilePath, "fitness-gate-blocking")
		cleanCmd.Dir = cleanDir
		cleanCmd.Env = filteredEnv()
		if out, err := cleanCmd.CombinedOutput(); err != nil {
			t.Fatalf("TC-197-02: clean fixture failed fitness-gate-blocking: %v\n%s", err, out)
		}

		cases := []struct {
			name    string
			relFile string
			source  string
		}{
			{
				name:    "internal_cli_skip_flag",
				relFile: "internal/cli/bypass_197.go",
				source:  "package clean\n\nvar bypassFlag = \"--skip-verify\"\n",
			},
			{
				name:    "internal_runtime_skip_env",
				relFile: "internal/runtime/bypass_197.go",
				source:  "package clean\n\nconst envKey = \"SKIP_VERIFY\"\n",
			},
			{
				name:    "internal_recipe_conditional_skip",
				relFile: "internal/recipe/subrecipe/bypass_197.go",
				source:  "package clean\n\nfunc check(skip bool) { if skip { return } }\n",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fixtureDir := seedCleanGateDirs(t)
				writeFile(t, filepath.Join(fixtureDir, tc.relFile), tc.source)

				cmd := exec.Command("make", "-f", makefilePath, "fitness-gate-blocking")
				cmd.Dir = fixtureDir
				cmd.Env = filteredEnv()
				outBytes, err := cmd.CombinedOutput()
				out := string(outBytes)
				if err == nil {
					t.Fatalf("TC-197-02 (%s): expected fitness-gate-blocking to fail, but it exited 0:\n%s", tc.name, out)
				}
				if !strings.Contains(out, "FAIL fitness-gate-blocking") || !strings.Contains(out, tc.relFile) {
					t.Fatalf("TC-197-02 (%s): expected FAIL naming %q, got:\n%s", tc.name, tc.relFile, out)
				}
			})
		}
	})

	t.Run("F-010_catches_executor_import_in_orchestrator_subpackage", func(t *testing.T) {
		modDir := t.TempDir()
		writeFile(t, filepath.Join(modDir, "go.mod"), "module github.com/tkdtaylor/agent-builder\n\ngo 1.26.3\n")
		writeFile(t, filepath.Join(modDir, "internal", "executor", "exec.go"), "package executor\n\nfunc Run() {}\n")
		writeFile(t, filepath.Join(modDir, "internal", "orchestrator", "orch.go"), "package orchestrator\n\nfunc Plan() {}\n")
		writeFile(t, filepath.Join(modDir, "internal", "orchestrator", "subpkg", "clean.go"), "package subpkg\n\nfunc Sub() {}\n")

		// Clean subpackage baseline passes.
		cleanCmd := exec.Command("make", "-f", makefilePath, "fitness-orchestrator-no-executor")
		cleanCmd.Dir = modDir
		cleanCmd.Env = filteredEnv()
		if out, err := cleanCmd.CombinedOutput(); err != nil {
			t.Fatalf("TC-197-02: clean orchestrator subpkg failed F-010: %v\n%s", err, out)
		}

		// Injecting a direct internal/executor import in internal/orchestrator/subpkg trips F-010.
		writeFile(t, filepath.Join(modDir, "internal", "orchestrator", "subpkg", "violator.go"),
			"package subpkg\n\nimport \"github.com/tkdtaylor/agent-builder/internal/executor\"\n\nfunc Bad() { executor.Run() }\n")

		badCmd := exec.Command("make", "-f", makefilePath, "fitness-orchestrator-no-executor")
		badCmd.Dir = modDir
		badCmd.Env = filteredEnv()
		outBytes, err := badCmd.CombinedOutput()
		out := string(outBytes)
		if err == nil {
			t.Fatalf("TC-197-02: expected F-010 to fail on orchestrator subpackage executor import, got exit 0:\n%s", out)
		}
		if !strings.Contains(out, "FAIL fitness-orchestrator-no-executor") ||
			!strings.Contains(out, "github.com/tkdtaylor/agent-builder/internal/executor") {
			t.Fatalf("TC-197-02: unexpected F-010 failure output:\n%s", out)
		}
	})
}
