package skill_test

import (
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/skill"
)

// TC-191-04: skill.SelectForGoal matches case-insensitive keywords/phrases on word
// boundaries and evaluates non-fallback skills ahead of fallback.
func TestTC191_04_SelectForGoalKeywordBoundaryAndPriority(t *testing.T) {
	reg := map[string]skill.Manifest{
		"aaa-coding-fallback": {
			Name:        "aaa-coding-fallback",
			Description: "default coding agent",
			Keywords:    []string{"report"},
			RecipeName:  "coding-agent",
		},
		"docs-fix": {
			Name:        "docs-fix",
			Description: "docsfix markdown lint",
			Keywords:    []string{"markdown", "markdown lint", "readme", "typo"},
			RecipeName:  "docs-fix",
		},
		"general-task": {
			Name:        "general-task",
			Description: "generaltask artifact synthesis",
			Keywords:    []string{"threat model", "report", "summarize", "summarizing", "draft"},
			RecipeName:  "general-task",
		},
	}

	t.Run("Specialized non-fallback skills evaluate ahead of fallback", func(t *testing.T) {
		got, err := skill.SelectForGoal(
			"Write a THREAT   MODEL report summarizing authentication risks",
			reg,
			"aaa-coding-fallback",
		)
		if err != nil {
			t.Fatalf("SelectForGoal error: %v", err)
		}
		if got.RecipeName != "general-task" {
			t.Errorf("SelectForGoal selected %q, want %q", got.RecipeName, "general-task")
		}
	})

	t.Run("Case-insensitive multi-word phrase match", func(t *testing.T) {
		got, err := skill.SelectForGoal(
			"Fix MARKDOWN LINT formatting in docs/operating.md",
			reg,
			"aaa-coding-fallback",
		)
		if err != nil {
			t.Fatalf("SelectForGoal error: %v", err)
		}
		if got.RecipeName != "docs-fix" {
			t.Errorf("SelectForGoal selected %q, want %q", got.RecipeName, "docs-fix")
		}
	})

	t.Run("Word-boundary safety prevents substring misfires", func(t *testing.T) {
		nonMatching := []string{
			"Implement telemetry reporter in internal/metrics/reporting.go",
			"Refactor draft_handler in internal/api/redraft.go",
			"Parse submarkdown token stream in lexer.go",
		}
		for _, goal := range nonMatching {
			got, err := skill.SelectForGoal(goal, reg, "aaa-coding-fallback")
			if err != nil {
				t.Fatalf("SelectForGoal(%q) error: %v", goal, err)
			}
			if got.RecipeName != "coding-agent" {
				t.Errorf("SelectForGoal(%q) = %q, want fallback %q (substring must not cross word boundary)", goal, got.RecipeName, "coding-agent")
			}
		}
	})
}

// TC-191-07 (F-016): internal/skill remains a strict stdlib-only leaf package.
func TestTC191_07_SkillPackageStdlibIsolationF016(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(path, "github.com/tkdtaylor/agent-builder/") {
				t.Errorf("F-016 violation: internal/skill/%s imports internal package %q", name, path)
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected to inspect at least one non-test Go file in internal/skill")
	}
}
