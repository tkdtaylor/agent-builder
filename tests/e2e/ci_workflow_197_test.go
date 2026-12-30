package e2e_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TC-197-01: CI workflow parses and enforces gofmt, golangci-lint, go test -race,
// make fitness, and scripts/check-task-state.sh; Makefile test target runs -race.
func TestTC197_01_CIWorkflowAndMakefileRace(t *testing.T) {
	root := projectRoot(t)

	workflowPath := filepath.Join(root, ".github", "workflows", "ci.yml")
	workflow := readFile(t, workflowPath)

	requiredWorkflowSnippets := []string{
		"push:",
		"pull_request:",
		"actions/checkout@v4",
		"actions/setup-go@v5",
		`go-version: "1.26.3"`,
		"actions/setup-python@v5",
		`python-version: "3.12"`,
		"gofmt -l .",
		"golangci-lint run",
		"go test -race -count=1 ./...",
		"make fitness",
		"bash scripts/check-task-state.sh",
	}
	for _, snippet := range requiredWorkflowSnippets {
		if !strings.Contains(workflow, snippet) {
			t.Errorf("TC-197-01: .github/workflows/ci.yml missing %q", snippet)
		}
	}

	goMod := readFile(t, filepath.Join(root, "go.mod"))
	if !strings.Contains(goMod, "go 1.26.3") {
		t.Fatalf("TC-197-01: expected go.mod to declare go 1.26.3, got:\n%s", goMod)
	}

	makefile := readFile(t, filepath.Join(root, "Makefile"))
	if !strings.Contains(makefile, "test:\n\tgo test -race ./...") {
		t.Errorf("TC-197-01: Makefile test target does not invoke 'go test -race ./...'")
	}

	cmd := exec.Command("make", "-n", "check")
	cmd.Dir = root
	cmd.Env = filteredEnv()
	dryRunBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("TC-197-01: make -n check failed: %v\n%s", err, dryRunBytes)
	}
	dryRun := string(dryRunBytes)
	for _, want := range []string{
		"golangci-lint run",
		"go test -race ./...",
		"All fitness checks passed.",
		"All checks passed.",
	} {
		if !strings.Contains(dryRun, want) {
			t.Errorf("TC-197-01: make -n check output missing %q:\n%s", want, dryRun)
		}
	}
}
