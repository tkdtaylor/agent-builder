package runtime

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/tkdtaylor/agent-builder/internal/recipe/generaltask"
	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type testCompleterStub struct {
	content string
}

func (s *testCompleterStub) Complete(ctx context.Context, entry registry.RegistryEntry, prompt string) (string, error) {
	return s.content, nil
}

// TC-183-03: End-to-end runtime.Run with "general-task" recipe.
func TestTC183_03_GeneralTaskRecipeEndToEnd(t *testing.T) {
	fakeSandbox := writeFakeSandboxBin(t)

	withCatalog(t, registry.RegistryEntry{
		ID:             "ollama-test-entry",
		Harness:        registry.HarnessOllamaNative,
		CapabilityTier: 1,
		CostWeight:     1,
		Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
	})

	tempDir := t.TempDir()
	outputFilePath := filepath.Join(tempDir, "output", "threat-summary.md")
	expectedOutput := "# Threat Summary\n\nSecurity posture evaluated: all services compliant."

	runRecordFile := filepath.Join(tempDir, "run-record.ndjson")

	var stdout bytes.Buffer
	cfg := Config{
		RecipeName: "general-task",
		DispatchedTask: &supervisor.Task{
			ID:   "gen-1",
			Spec: "draft threat summary",
		},
		Completer: &testCompleterStub{
			content: expectedOutput,
		},
		OutputFile:     outputFilePath,
		ExecSandboxBin: fakeSandbox,
		RunRecordPath:  runRecordFile,
		RunTimeout:     10 * time.Second,
		MaxAttempts:    1,
		// Worktree and PublishRemote intentionally left empty
		Worktree:      "",
		PublishRemote: "",
	}

	err := Run(context.Background(), cfg, &stdout)
	if err != nil {
		t.Fatalf("Run() unexpected error: %v; stdout: %s", err, stdout.String())
	}

	// Verify OutputFile was populated with completion text
	data, err := os.ReadFile(outputFilePath)
	if err != nil {
		t.Fatalf("read output file: %v", err)
	}
	if string(data) != expectedOutput {
		t.Errorf("output file content = %q, want %q", string(data), expectedOutput)
	}

	// Verify stdout shows completion
	outStr := stdout.String()
	if !strings.Contains(outStr, "run completed: task gen-1") {
		t.Errorf("stdout missing 'run completed: task gen-1': %s", outStr)
	}

	// Verify run record shows successful gate and publication without git or gh
	recordBytes, err := os.ReadFile(runRecordFile)
	if err != nil {
		t.Fatalf("read run record file: %v", err)
	}
	recordStr := string(recordBytes)
	if !strings.Contains(recordStr, "gate passed") {
		t.Errorf("run record missing 'gate passed': %s", recordStr)
	}
	if !strings.Contains(recordStr, "publication recorded") {
		t.Errorf("run record missing 'publication recorded': %s", recordStr)
	}
}
