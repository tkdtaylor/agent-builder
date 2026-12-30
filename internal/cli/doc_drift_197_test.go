package cli

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TC-197-05: Spec drift assertions across docs/spec/, docs/architecture/, and docs/tasks/test-specs/
func TestTC197_05_SpecAndDocReconciliation(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("TC-197-05: resolve repo root: %v", err)
	}

	t.Run("a_behaviors_unique_headings_and_no_srt_in_B019", func(t *testing.T) {
		behaviors := readRepoFile197(t, root, "docs/spec/behaviors.md")
		headingRe := regexp.MustCompile(`(?m)^### (B-\d+):`)
		matches := headingRe.FindAllStringSubmatch(behaviors, -1)
		if len(matches) < 46 {
			t.Fatalf("TC-197-05(a): expected at least 46 B-NNN headings in behaviors.md, got %d", len(matches))
		}
		seen := make(map[string]int, len(matches))
		for _, m := range matches {
			id := m[1]
			seen[id]++
			if seen[id] > 1 {
				t.Errorf("TC-197-05(a): duplicate behavior heading %s in docs/spec/behaviors.md", id)
			}
		}
		if seen["B-046"] != 1 {
			t.Errorf("TC-197-05(a): expected unique B-046 heading in docs/spec/behaviors.md, got count=%d", seen["B-046"])
		}

		b019 := extractSection197(t, behaviors, "### B-019:", "### B-020:")
		lowerB019 := strings.ToLower(b019)
		if strings.Contains(lowerB019, "sandbox-runtime") || strings.Contains(lowerB019, "sandbox runtime") {
			t.Errorf("TC-197-05(a): B-019 still contains stale sandbox-runtime claim:\n%s", b019)
		}
	})

	t.Run("b_data_model_durable_stores_and_runtime_config", func(t *testing.T) {
		dataModel := readRepoFile197(t, root, "docs/spec/data-model.md")
		persistent := extractSection197(t, dataModel, "## Persistent state", "## In-memory state")
		for _, tokenStr := range []string{
			"internal/runstore",
			"AGENT_BUILDER_RUN_STORE_DIR",
			"DurableStore",
			"PlanStore",
			"AGENT_BUILDER_PLAN_STORE_DIR",
			"AGENT_BUILDER_TELEGRAM_APPROVED_STORE",
		} {
			if !strings.Contains(persistent, tokenStr) {
				t.Errorf("TC-197-05(b): docs/spec/data-model.md Persistent state missing %q", tokenStr)
			}
		}
		if strings.Contains(persistent, "stateless orchestrator process") {
			t.Errorf("TC-197-05(b): docs/spec/data-model.md still claims stateless-only orchestrator process")
		}

		runWiring := extractSection197(t, dataModel, "### State: Default Run Wiring", "### State: Branch Publisher")
		for _, field := range []string{
			"ClaudeOAuthToken",
			"ExecSandboxBin",
			"RecipeName",
			"OutputFile",
			"DispatchedTask",
			"OnRequireApproval",
			"EgressAllowlist",
		} {
			if !strings.Contains(runWiring, field) {
				t.Errorf("TC-197-05(b): docs/spec/data-model.md runtime.Config section missing field %q", field)
			}
		}
		if strings.Contains(runWiring, "SandboxRuntime") || strings.Contains(runWiring, "sandboxruntime.Runner") {
			t.Errorf("TC-197-05(b): docs/spec/data-model.md runtime.Config section still references retired SandboxRuntime / sandboxruntime.Runner")
		}
	})

	t.Run("c_interfaces_completer_executor_signature_and_cli_synopsis", func(t *testing.T) {
		interfacesDoc := readRepoFile197(t, root, "docs/spec/interfaces.md")
		sig := extractFuncSignature197(t, filepath.Join(root, "internal/executor/completer_executor.go"), "NewCompleterExecutor")
		if !strings.Contains(interfacesDoc, sig) {
			t.Errorf("TC-197-05(c): docs/spec/interfaces.md does not contain live NewCompleterExecutor signature %q", sig)
		}

		cliSynopsis := extractSection197(t, interfacesDoc, "### CLI", "| Subcommand / flag |")
		for _, expected := range []string{
			"daemon",
			"ask [--entry <id>] <prompt>",
		} {
			if !strings.Contains(cliSynopsis, expected) {
				t.Errorf("TC-197-05(c): docs/spec/interfaces.md CLI synopsis missing %q", expected)
			}
		}
		if strings.Contains(interfacesDoc, "sandboxruntime.Runner") {
			t.Errorf("TC-197-05(c): docs/spec/interfaces.md still references retired sandboxruntime.Runner")
		}
	})

	t.Run("d_architecture_no_internal_scheduler_and_four_skills", func(t *testing.T) {
		archDoc := readRepoFile197(t, root, "docs/spec/architecture.md")
		if strings.Contains(archDoc, "internal/scheduler") {
			t.Errorf("TC-197-05(d): docs/spec/architecture.md still references nonexistent internal/scheduler package")
		}
		if !strings.Contains(archDoc, "internal/cli/schedule.go") {
			t.Errorf("TC-197-05(d): docs/spec/architecture.md missing internal/cli/schedule.go scheduler path")
		}

		var skillRow string
		for _, line := range strings.Split(archDoc, "\n") {
			if strings.Contains(line, "| Skill Registry |") {
				skillRow = line
				break
			}
		}
		if skillRow == "" {
			t.Fatalf("TC-197-05(d): Skill Registry row not found in docs/spec/architecture.md")
		}
		for _, skillName := range []string{"coding-agent", "docs-fix", "agent-builder-worker", "general-task"} {
			if !strings.Contains(skillRow, skillName) {
				t.Errorf("TC-197-05(d): Skill Registry row in docs/spec/architecture.md missing built-in skill %q", skillName)
			}
		}
	})

	t.Run("e_configuration_intake_and_two_level_approval_grammars", func(t *testing.T) {
		cfgDoc := readRepoFile197(t, root, "docs/spec/configuration.md")
		for _, expected := range []string{
			"| `AGENT_BUILDER_INTAKE` |",
			"`approve <goalID>`",
			"`approve <goalID> <taskID>`",
			"`deny <goalID>`",
			"`deny <goalID> <taskID>`",
			"pair approve <id>",
			"pair deny <id>",
		} {
			if !strings.Contains(cfgDoc, expected) {
				t.Errorf("TC-197-05(e): docs/spec/configuration.md missing %q", expected)
			}
		}
		if strings.Contains(cfgDoc, "srt --settings") || strings.Contains(cfgDoc, "| sandbox-runtime backend |") {
			t.Errorf("TC-197-05(e): docs/spec/configuration.md still contains retired sandbox-runtime deployment row")
		}
	})

	t.Run("f_test_spec_relative_links_resolve", func(t *testing.T) {
		pattern := filepath.Join(root, "docs", "tasks", "test-specs", "*-test-spec.md")
		specFiles, globErr := filepath.Glob(pattern)
		if globErr != nil {
			t.Fatalf("TC-197-05(f): glob test specs: %v", globErr)
		}
		if len(specFiles) < 197 {
			t.Fatalf("TC-197-05(f): expected at least 197 test-spec files, got %d", len(specFiles))
		}

		mdLinkRe := regexp.MustCompile(`\[[^\]]+\]\(([^)]+)\)`)
		taskMetaRe := regexp.MustCompile(`(?m)^\*\*(?:Linked task|Task):\*\*\s+` + "`" + `([^` + "`" + `]+\.md)` + "`")

		checkedLinks := 0
		for _, specPath := range specFiles {
			rawBytes, readErr := os.ReadFile(specPath)
			if readErr != nil {
				t.Fatalf("TC-197-05(f): read %s: %v", specPath, readErr)
			}
			fencedStripped := stripFencedCodeBlocks197(string(rawBytes))
			linkStripped := stripInlineCodeSpans197(fencedStripped)
			specDir := filepath.Dir(specPath)
			relSpec, relErr := filepath.Rel(root, specPath)
			if relErr != nil {
				relSpec = specPath
			}

			for _, m := range mdLinkRe.FindAllStringSubmatch(linkStripped, -1) {
				target := strings.TrimSpace(m[1])
				if target == "" ||
					strings.HasPrefix(target, "#") ||
					strings.HasPrefix(target, "http://") ||
					strings.HasPrefix(target, "https://") ||
					strings.HasPrefix(target, "mailto:") {
					continue
				}
				if idx := strings.IndexByte(target, '#'); idx >= 0 {
					target = target[:idx]
				}
				if target == "" {
					continue
				}
				resolved := filepath.Join(specDir, filepath.FromSlash(target))
				info, statErr := os.Stat(resolved)
				if statErr != nil || info.IsDir() {
					t.Errorf("TC-197-05(f): broken relative link %q in %s (resolved: %s, err: %v)", m[1], relSpec, resolved, statErr)
				}
				checkedLinks++
			}

			for _, m := range taskMetaRe.FindAllStringSubmatch(fencedStripped, -1) {
				taskRel := strings.TrimSpace(m[1])
				resolved := filepath.Join(root, filepath.FromSlash(taskRel))
				if strings.HasPrefix(taskRel, "../") {
					resolved = filepath.Join(specDir, filepath.FromSlash(taskRel))
				}
				info, statErr := os.Stat(resolved)
				if statErr != nil || info.IsDir() {
					t.Errorf("TC-197-05(f): broken task metadata path %q in %s (resolved: %s, err: %v)", taskRel, relSpec, resolved, statErr)
				}
				checkedLinks++
			}
		}
		if checkedLinks == 0 {
			t.Fatalf("TC-197-05(f): expected positive number of checked test-spec links, got 0")
		}
	})

	t.Run("g_fitness_diagrams_render_passes", func(t *testing.T) {
		cmd := exec.Command("make", "fitness-diagrams-render")
		cmd.Dir = root
		outBytes, runErr := cmd.CombinedOutput()
		out := string(outBytes)
		if runErr != nil {
			t.Fatalf("TC-197-05(g): make fitness-diagrams-render failed (%v):\n%s", runErr, out)
		}
		if !strings.Contains(out, "PASS fitness-diagrams-render") {
			t.Fatalf("TC-197-05(g): unexpected fitness-diagrams-render output:\n%s", out)
		}
	})
}

func readRepoFile197(t *testing.T, root, rel string) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	b, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("TC-197-05: read %s: %v", rel, err)
	}
	return string(b)
}

func extractSection197(t *testing.T, doc, startMarker, endMarker string) string {
	t.Helper()
	startIdx := strings.Index(doc, startMarker)
	if startIdx < 0 {
		t.Fatalf("TC-197-05: start marker %q not found", startMarker)
	}
	rest := doc[startIdx:]
	if endMarker == "" {
		return rest
	}
	endIdx := strings.Index(rest[len(startMarker):], endMarker)
	if endIdx < 0 {
		t.Fatalf("TC-197-05: end marker %q not found after %q", endMarker, startMarker)
	}
	return rest[:len(startMarker)+endIdx]
}

func extractFuncSignature197(t *testing.T, goFile, funcName string) string {
	t.Helper()
	fset := token.NewFileSet()
	fileAST, err := parser.ParseFile(fset, goFile, nil, 0)
	if err != nil {
		t.Fatalf("TC-197-05: parse %s: %v", goFile, err)
	}
	for _, decl := range fileAST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != funcName {
			continue
		}
		sigOnly := &ast.FuncDecl{
			Name: fn.Name,
			Type: fn.Type,
		}
		var buf bytes.Buffer
		if fmtErr := format.Node(&buf, fset, sigOnly); fmtErr != nil {
			t.Fatalf("TC-197-05: format signature for %s: %v", funcName, fmtErr)
		}
		return strings.TrimSpace(buf.String())
	}
	t.Fatalf("TC-197-05: function %s not found in %s", funcName, goFile)
	return ""
}

func stripFencedCodeBlocks197(md string) string {
	var out strings.Builder
	inFence := false
	for _, line := range strings.Split(md, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if !inFence {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

var inlineCodeSpan197Re = regexp.MustCompile("`[^`\\n]+`")

func stripInlineCodeSpans197(md string) string {
	return inlineCodeSpan197Re.ReplaceAllString(md, "CODE")
}
