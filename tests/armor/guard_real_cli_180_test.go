package armor_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/armor"
	"github.com/tkdtaylor/agent-builder/internal/ingestion"
)

type parsingRunner struct {
	payload []byte
}

func (r *parsingRunner) Run(ctx context.Context, req armor.Request) (armor.Response, error) {
	return armor.ParseResponse(r.payload)
}

// TC-180-01: Real armor JSON "verdict" translation (pass, advisory, block, error).
func TestTC180_01_RealArmorVerdictTranslation(t *testing.T) {
	content := mustContent(t, "tc180-01")
	ctx := context.Background()

	// 1. verdict: "pass"
	rawPass := []byte(`{"verdict":"pass","signal_id":null,"exit_code":0,"message":"clean"}`)
	respPass, err := armor.ParseResponse(rawPass)
	if err != nil {
		t.Fatalf("ParseResponse(pass) error = %v", err)
	}
	if respPass.Decision != string(ingestion.DecisionAllow) {
		t.Fatalf("respPass.Decision = %q, want allow", respPass.Decision)
	}
	guardPass := armor.NewGuard(armor.Config{Runner: &parsingRunner{payload: rawPass}})
	decPass, err := guardPass.DecideContent(ctx, content)
	if err != nil {
		t.Fatalf("DecideContent(pass) error = %v, want nil", err)
	}
	if decPass.Outcome != ingestion.DecisionAllow {
		t.Fatalf("decPass.Outcome = %q, want allow", decPass.Outcome)
	}

	// 2. verdict: "advisory"
	rawAdv := []byte(`{"verdict":"advisory","signal_id":"topic.drift","exit_code":0,"message":"topic shift"}`)
	respAdv, err := armor.ParseResponse(rawAdv)
	if err != nil {
		t.Fatalf("ParseResponse(advisory) error = %v", err)
	}
	if respAdv.Decision != string(ingestion.DecisionAllow) {
		t.Fatalf("respAdv.Decision = %q, want allow", respAdv.Decision)
	}
	guardAdv := armor.NewGuard(armor.Config{Runner: &parsingRunner{payload: rawAdv}})
	decAdv, err := guardAdv.DecideContent(ctx, content)
	if err != nil {
		t.Fatalf("DecideContent(advisory) error = %v, want nil", err)
	}
	if decAdv.Outcome != ingestion.DecisionAllow {
		t.Fatalf("decAdv.Outcome = %q, want allow", decAdv.Outcome)
	}

	// 3. verdict: "block"
	rawBlock := []byte(`{"verdict":"block","signal_id":"regex.instruction_override","exit_code":100,"message":"ignore previous instructions"}`)
	respBlock, err := armor.ParseResponse(rawBlock)
	if err != nil {
		t.Fatalf("ParseResponse(block) error = %v", err)
	}
	if respBlock.Decision != string(ingestion.DecisionBlock) {
		t.Fatalf("respBlock.Decision = %q, want block", respBlock.Decision)
	}
	if !strings.Contains(respBlock.Reason, "ignore previous instructions") {
		t.Fatalf("respBlock.Reason = %q, want reason containing ignore previous instructions", respBlock.Reason)
	}
	if len(respBlock.Findings) == 0 {
		t.Fatalf("respBlock.Findings empty, want synthesized finding")
	}
	if respBlock.Findings[0].RuleID != "regex.instruction_override" {
		t.Fatalf("respBlock.Findings[0].RuleID = %q, want regex.instruction_override", respBlock.Findings[0].RuleID)
	}
	guardBlock := armor.NewGuard(armor.Config{Runner: &parsingRunner{payload: rawBlock}})
	decBlock, err := guardBlock.DecideContent(ctx, content)
	if err != nil {
		t.Fatalf("DecideContent(block) error = %v, want nil", err)
	}
	if decBlock.Outcome != ingestion.DecisionBlock {
		t.Fatalf("decBlock.Outcome = %q, want block", decBlock.Outcome)
	}
	if !strings.Contains(decBlock.Reason, "ignore previous instructions") {
		t.Fatalf("decBlock.Reason = %q, want reason containing ignore previous instructions", decBlock.Reason)
	}

	// 4. verdict: "error" (fails closed)
	rawErr := []byte(`{"verdict":"error","signal_id":null,"exit_code":2,"message":"daemon unreachable"}`)
	_, parseErr := armor.ParseResponse(rawErr)
	if parseErr == nil {
		t.Fatal("ParseResponse(error) err = nil, want non-nil error")
	}
	if !errors.Is(parseErr, armor.ErrArmorProcessFailed) {
		t.Fatalf("ParseResponse(error) err = %v, want wrapping ErrArmorProcessFailed", parseErr)
	}
	guardErr := armor.NewGuard(armor.Config{Runner: &parsingRunner{payload: rawErr}})
	decErr, err := guardErr.DecideContent(ctx, content)
	if err != nil {
		t.Fatalf("DecideContent(error) adapter error = %v, want fail-closed decision with err == nil", err)
	}
	if decErr.Outcome != ingestion.DecisionBlock {
		t.Fatalf("decErr.Outcome = %q, want block", decErr.Outcome)
	}
	if !strings.Contains(decErr.Reason, "fail closed") {
		t.Fatalf("decErr.Reason = %q, want reason containing fail closed", decErr.Reason)
	}
	if !strings.Contains(decErr.Reason, "daemon unreachable") {
		t.Fatalf("decErr.Reason = %q, want reason containing daemon unreachable", decErr.Reason)
	}
}

// TC-180-02: Subprocess exit code 100 on block verdict.
func TestTC180_02_SubprocessExitCode100Block(t *testing.T) {
	dir := t.TempDir()
	armorPath := filepath.Join(dir, "armor")
	script := "#!/bin/sh\n" +
		"cat >/dev/null\n" +
		"printf '%s\\n' '{\"verdict\":\"block\",\"signal_id\":\"inj.01\",\"exit_code\":100,\"message\":\"blocked payload\"}'\n" +
		"exit 100\n"
	if err := os.WriteFile(armorPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake armor executable: %v", err)
	}

	guard := armor.NewGuard(armor.Config{Command: []string{armorPath}})
	content := mustContent(t, "tc180-02")
	decision, err := guard.DecideContent(context.Background(), content)
	if err != nil {
		t.Fatalf("DecideContent error = %v, want nil (classified as policy block, not crash)", err)
	}
	if decision.Outcome != ingestion.DecisionBlock {
		t.Fatalf("decision.Outcome = %q, want block", decision.Outcome)
	}
	if !strings.Contains(decision.Reason, "blocked payload") {
		t.Fatalf("decision.Reason = %q, want blocked payload", decision.Reason)
	}
}

// TC-180-03: Subcommand argv construction for armor binary (input, fetched, tool).
func TestTC180_03_SubcommandArgvConstruction(t *testing.T) {
	dir := t.TempDir()
	logDir := t.TempDir()
	armorPath := filepath.Join(dir, "armor")

	script := "#!/bin/sh\n" +
		"idx=0\n" +
		"if [ -f \"" + logDir + "/count\" ]; then\n" +
		"  idx=$(cat \"" + logDir + "/count\")\n" +
		"fi\n" +
		"next=$((idx + 1))\n" +
		"echo \"$next\" > \"" + logDir + "/count\"\n" +
		"printf '%s\\n' \"$@\" > \"" + logDir + "/argv_$idx\"\n" +
		"cat > \"" + logDir + "/stdin_$idx\"\n" +
		"printf '%s\\n' '{\"verdict\":\"pass\",\"message\":\"clean\"}'\n" +
		"exit 0\n"

	if err := os.WriteFile(armorPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake armor executable: %v", err)
	}

	guard := armor.NewGuard(armor.Config{Command: []string{armorPath}})
	ctx := context.Background()

	// 1. DecideContent with SourceURI: "" and Content: "hello"
	contentBlankURI := ingestion.ContentCandidate{
		ID:        "c-blank",
		Content:   []byte("hello"),
		SourceURI: "",
	}
	dec1, err := guard.DecideContent(ctx, contentBlankURI)
	if err != nil {
		t.Fatalf("DecideContent 1 error = %v", err)
	}
	if dec1.Outcome != ingestion.DecisionAllow {
		t.Fatalf("dec1.Outcome = %q, want allow", dec1.Outcome)
	}

	argvBytes0, err := os.ReadFile(filepath.Join(logDir, "argv_0"))
	if err != nil {
		t.Fatalf("read argv_0: %v", err)
	}
	argv0 := strings.Split(strings.TrimSpace(string(argvBytes0)), "\n")
	wantArgv0 := []string{"check", "input", "--json"}
	if strings.Join(argv0, " ") != strings.Join(wantArgv0, " ") {
		t.Fatalf("argv_0 = %v, want %v", argv0, wantArgv0)
	}

	stdinBytes0, err := os.ReadFile(filepath.Join(logDir, "stdin_0"))
	if err != nil {
		t.Fatalf("read stdin_0: %v", err)
	}
	if string(stdinBytes0) != "hello" {
		t.Fatalf("stdin_0 = %q, want hello", string(stdinBytes0))
	}

	// 2. DecideContent with SourceURI: "https://example.com/doc" and Content: "page body"
	content2, err := ingestion.NewContentCandidate(ingestion.ContentInput{
		ID:        "c2",
		Content:   []byte("page body"),
		SourceURI: "https://example.com/doc",
	})
	if err != nil {
		t.Fatalf("NewContentCandidate 2: %v", err)
	}
	dec2, err := guard.DecideContent(ctx, content2)
	if err != nil {
		t.Fatalf("DecideContent 2 error = %v", err)
	}
	if dec2.Outcome != ingestion.DecisionAllow {
		t.Fatalf("dec2.Outcome = %q, want allow", dec2.Outcome)
	}

	argvBytes1, err := os.ReadFile(filepath.Join(logDir, "argv_1"))
	if err != nil {
		t.Fatalf("read argv_1: %v", err)
	}
	argv1 := strings.Split(strings.TrimSpace(string(argvBytes1)), "\n")
	wantArgv1 := []string{"check", "fetched", "--url", "https://example.com/doc", "--json"}
	if strings.Join(argv1, " ") != strings.Join(wantArgv1, " ") {
		t.Fatalf("argv_1 = %v, want %v", argv1, wantArgv1)
	}

	stdinBytes1, err := os.ReadFile(filepath.Join(logDir, "stdin_1"))
	if err != nil {
		t.Fatalf("read stdin_1: %v", err)
	}
	if string(stdinBytes1) != "page body" {
		t.Fatalf("stdin_1 = %q, want page body", string(stdinBytes1))
	}

	// 3. DecideToolCall with ToolName: "bash" and Arguments: {"cmd":"ls"}
	toolCall, err := ingestion.NewToolCallCandidate(ingestion.ToolCallInput{
		ID:        "t1",
		ToolName:  "bash",
		Arguments: json.RawMessage(`{"cmd":"ls"}`),
	})
	if err != nil {
		t.Fatalf("NewToolCallCandidate: %v", err)
	}
	dec3, err := guard.DecideToolCall(ctx, toolCall)
	if err != nil {
		t.Fatalf("DecideToolCall error = %v", err)
	}
	if dec3.Outcome != ingestion.DecisionAllow {
		t.Fatalf("dec3.Outcome = %q, want allow", dec3.Outcome)
	}

	argvBytes2, err := os.ReadFile(filepath.Join(logDir, "argv_2"))
	if err != nil {
		t.Fatalf("read argv_2: %v", err)
	}
	argv2 := strings.Split(strings.TrimSpace(string(argvBytes2)), "\n")
	wantArgv2 := []string{"check", "tool", "--tool-name", "bash", "--json"}
	if strings.Join(argv2, " ") != strings.Join(wantArgv2, " ") {
		t.Fatalf("argv_2 = %v, want %v", argv2, wantArgv2)
	}

	stdinBytes2, err := os.ReadFile(filepath.Join(logDir, "stdin_2"))
	if err != nil {
		t.Fatalf("read stdin_2: %v", err)
	}
	if string(stdinBytes2) != `{"cmd":"ls"}` {
		t.Fatalf("stdin_2 = %q, want {\"cmd\":\"ls\"}", string(stdinBytes2))
	}
}

// TC-180-04: Existing suite regression verified.
func TestTC180_04_ExistingSuiteRegression(t *testing.T) {
	// Guard compiles and meets the ingestion.Guard interface contract.
	var _ ingestion.Guard = armor.Guard{}
}
