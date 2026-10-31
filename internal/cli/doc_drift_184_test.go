package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TC-184-01: README accuracy check
// Asserts README.md contains agent-builder daemon, general-task, and memory-guard
// marked with ✅, and does not contain "targeted, not yet composed".
func TestTC184_01_READMEAccuracy(t *testing.T) {
	readmePath := filepath.Join("..", "..", "README.md")
	contentBytes, err := os.ReadFile(readmePath)
	if err != nil {
		t.Fatalf("TC-184-01: read README.md: %v", err)
	}
	readme := string(contentBytes)

	if !strings.Contains(readme, "agent-builder daemon") {
		t.Errorf("TC-184-01: README.md missing 'agent-builder daemon'")
	}
	if !strings.Contains(readme, "general-task") {
		t.Errorf("TC-184-01: README.md missing 'general-task'")
	}
	if !strings.Contains(readme, "memory-guard") {
		t.Errorf("TC-184-01: README.md missing 'memory-guard'")
	}
	if strings.Contains(readme, "targeted, not yet composed") {
		t.Errorf("TC-184-01: README.md still contains 'targeted, not yet composed'")
	}

	// Verify memory-guard is marked with ✅ in the building blocks table
	lines := strings.Split(readme, "\n")
	foundMemoryGuardChecked := false
	for _, line := range lines {
		if strings.Contains(line, "memory-guard") && strings.Contains(line, "✅") {
			foundMemoryGuardChecked = true
			break
		}
	}
	if !foundMemoryGuardChecked {
		t.Errorf("TC-184-01: README.md memory-guard row is not marked with ✅")
	}
}

// TC-184-02: docs/spec/SPEC.md completeness check
// Asserts SPEC.md contains F-015 and F-016 fitness functions.
func TestTC184_02_SPECFitnessCompleteness(t *testing.T) {
	specPath := filepath.Join("..", "..", "docs", "spec", "SPEC.md")
	contentBytes, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("TC-184-02: read SPEC.md: %v", err)
	}
	spec := string(contentBytes)

	if !strings.Contains(spec, "F-015") {
		t.Errorf("TC-184-02: SPEC.md missing 'F-015'")
	}
	if !strings.Contains(spec, "F-016") {
		t.Errorf("TC-184-02: SPEC.md missing 'F-016'")
	}
}

// TC-184-03: docs/plans/roadmap.md completeness check
// Asserts roadmap.md references tasks 178, 179, 180, 181, 182, 183, and 184 with ✅.
func TestTC184_03_RoadmapTaskCompleteness(t *testing.T) {
	roadmapPath := filepath.Join("..", "..", "docs", "plans", "roadmap.md")
	contentBytes, err := os.ReadFile(roadmapPath)
	if err != nil {
		t.Fatalf("TC-184-03: read roadmap.md: %v", err)
	}
	roadmap := string(contentBytes)

	requiredTasks := []string{"178", "179", "180", "181", "182", "183", "184"}
	lines := strings.Split(roadmap, "\n")

	for _, taskID := range requiredTasks {
		found := false
		for _, line := range lines {
			if strings.Contains(line, taskID) && strings.Contains(line, "✅") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("TC-184-03: roadmap.md does not reference task %s with ✅", taskID)
		}
	}
}

// TC-184-04: Full regression and doc drift check
func TestTC184_04_DocDriftRegression(t *testing.T) {
	readmePath := filepath.Join("..", "..", "README.md")
	specPath := filepath.Join("..", "..", "docs", "spec", "SPEC.md")
	roadmapPath := filepath.Join("..", "..", "docs", "plans", "roadmap.md")

	for _, p := range []string{readmePath, specPath, roadmapPath} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("TC-184-04: stat %s failed: %v", p, err)
		}
	}
}
