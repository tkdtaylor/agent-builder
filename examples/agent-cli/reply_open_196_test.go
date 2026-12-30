package main

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/envelope"
)

// TestTC196_04_ReplyOpenRejectsSwappedRolesAndInvalidOrchEdPub tests TC-196-04:
// (a) reply-open rejects an envelope signed with orchestrator keys when From/To
// roles are swapped ("operator" -> "orchestrator"), exiting ExitGeneric with
// empty Stdout and naming role mismatch on Stderr.
// (b) reply-open rejects a keyfile whose OrchEdPub decodes to 16 bytes before
// verification, naming invalid OrchEdPub key length.
// (c) reply-open caps oversized envelope input via io.LimitReader.
func TestTC196_04_ReplyOpenRejectsSwappedRolesAndInvalidOrchEdPub(t *testing.T) {
	keys, err := GenerateKeys()
	if err != nil {
		t.Fatalf("GenerateKeys failed: %v", err)
	}

	keyfilePath := filepath.Join(t.TempDir(), "operator.json")
	if err := WriteKeyfile(keyfilePath, keys); err != nil {
		t.Fatalf("WriteKeyfile failed: %v", err)
	}

	// Part (a): Valid orchestrator seal+signature, but swapped From/To roles.
	ciphertext, nonce, err := envelope.Seal([]byte("secret operator reply"), keys.OrchXPriv, keys.OperatorXPub)
	if err != nil {
		t.Fatalf("Seal failed: %v", err)
	}
	swappedEnv := envelope.Envelope{
		From:    "operator",
		To:      "orchestrator",
		Nonce:   hex.EncodeToString(nonce[:]),
		TS:      envelope.NowRFC3339(),
		Payload: hex.EncodeToString(ciphertext),
	}
	signedSwapped, err := envelope.Sign(swappedEnv, keys.OrchEdPriv)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}
	swappedJSON, err := marshalJSON(signedSwapped)
	if err != nil {
		t.Fatalf("marshalJSON failed: %v", err)
	}

	var stdoutA, stderrA bytes.Buffer
	exitA := Main(Config{
		Args:   []string{"reply-open", "--keyfile", keyfilePath, "--envelope", string(swappedJSON)},
		Stdout: &stdoutA,
		Stderr: &stderrA,
	})
	if exitA != ExitGeneric {
		t.Fatalf("TC-196-04(a) exitCode = %d, want ExitGeneric (%d); stderr: %s", exitA, ExitGeneric, stderrA.String())
	}
	if stdoutA.Len() != 0 {
		t.Fatalf("TC-196-04(a) Stdout must be empty on role mismatch, got: %q", stdoutA.String())
	}
	if !strings.Contains(strings.ToLower(stderrA.String()), "role mismatch") {
		t.Fatalf("TC-196-04(a) Stderr = %q, want role mismatch message", stderrA.String())
	}

	// Part (b): Keyfile whose OrchEdPub decodes to 16 bytes instead of 32.
	shortKeyfilePath := filepath.Join(t.TempDir(), "short_orchedpub.json")
	shortKF := KeyFile{
		OperatorEdPriv: hexEncode(keys.OperatorEdPriv),
		OperatorXPriv:  hexEncode(keys.OperatorXPriv[:]),
		OrchEdPub:      hex.EncodeToString(make([]byte, 16)),
		OrchXPub:       hexEncode(keys.OrchXPub[:]),
	}
	shortKFBytes, err := marshalJSON(shortKF)
	if err != nil {
		t.Fatalf("marshalJSON short keyfile failed: %v", err)
	}
	if err := os.WriteFile(shortKeyfilePath, shortKFBytes, 0o600); err != nil {
		t.Fatalf("WriteFile short keyfile failed: %v", err)
	}

	// Pass unparseable envelope JSON to prove keyfile validation fails before envelope parsing/verification.
	var stdoutB, stderrB bytes.Buffer
	exitB := Main(Config{
		Args:   []string{"reply-open", "--keyfile", shortKeyfilePath, "--envelope", "{unparsed"},
		Stdout: &stdoutB,
		Stderr: &stderrB,
	})
	if exitB != ExitGeneric {
		t.Fatalf("TC-196-04(b) exitCode = %d, want ExitGeneric (%d); stderr: %s", exitB, ExitGeneric, stderrB.String())
	}
	if stdoutB.Len() != 0 {
		t.Fatalf("TC-196-04(b) Stdout must be empty, got: %q", stdoutB.String())
	}
	if !strings.Contains(stderrB.String(), "OrchEdPub") || !strings.Contains(strings.ToLower(stderrB.String()), "key length") {
		t.Fatalf("TC-196-04(b) Stderr = %q, want invalid OrchEdPub key length error", stderrB.String())
	}

	// Part (c): Oversized stdin input is rejected cleanly by bounded reader.
	oversized := bytes.Repeat([]byte("a"), maxReplyEnvelopeBytes+64)
	var stdoutC, stderrC bytes.Buffer
	exitC := Main(Config{
		Args:   []string{"reply-open", "--keyfile", keyfilePath},
		Stdin:  bytes.NewReader(oversized),
		Stdout: &stdoutC,
		Stderr: &stderrC,
	})
	if exitC != ExitGeneric {
		t.Fatalf("TC-196-04(c) exitCode = %d, want ExitGeneric (%d)", exitC, ExitGeneric)
	}
	if stdoutC.Len() != 0 {
		t.Fatalf("TC-196-04(c) Stdout must be empty, got: %q", stdoutC.String())
	}
	if !strings.Contains(stderrC.String(), "exceeds maximum size") {
		t.Fatalf("TC-196-04(c) Stderr = %q, want maximum size error", stderrC.String())
	}
}
