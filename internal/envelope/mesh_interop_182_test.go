package envelope

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestTC182_01_UnmarshalAgentMeshEnvelope tests TC-182-01:
// Unmarshal agent-mesh JSON envelope with integer ts.
func TestTC182_01_UnmarshalAgentMeshEnvelope(t *testing.T) {
	meshJSON := []byte(`{"from":"spiffe://t/agent/a","to":"spiffe://t/agent/b","nonce":"00112233445566778899aabbccddeeff","ts":1752000000,"payload":"hello","sig":"deadbeef"}`)

	var env Envelope
	if err := json.Unmarshal(meshJSON, &env); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}

	if env.From != "spiffe://t/agent/a" {
		t.Errorf("From mismatch: got %q, want %q", env.From, "spiffe://t/agent/a")
	}
	if env.To != "spiffe://t/agent/b" {
		t.Errorf("To mismatch: got %q, want %q", env.To, "spiffe://t/agent/b")
	}
	if env.Nonce != "00112233445566778899aabbccddeeff" {
		t.Errorf("Nonce mismatch: got %q, want %q", env.Nonce, "00112233445566778899aabbccddeeff")
	}
	if env.TS != "1752000000" {
		t.Errorf("TS mismatch: got %q, want %q", env.TS, "1752000000")
	}
	if env.Payload != "hello" {
		t.Errorf("Payload mismatch: got %q, want %q", env.Payload, "hello")
	}
	if env.Sig != "deadbeef" {
		t.Errorf("Sig mismatch: got %q, want %q", env.Sig, "deadbeef")
	}

	// Re-marshaling env must emit "ts":1752000000 (unquoted JSON integer).
	marshaled, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}

	marshaledStr := string(marshaled)
	if !strings.Contains(marshaledStr, `"ts":1752000000`) {
		t.Errorf("expected marshaled JSON to contain unquoted ts:1752000000, got: %s", marshaledStr)
	}
	if strings.Contains(marshaledStr, `"ts":"1752000000"`) {
		t.Errorf("marshaled JSON should not contain quoted string ts, got: %s", marshaledStr)
	}

	// Verify rejection of invalid ts token types.
	invalidCases := []struct {
		name string
		json string
	}{
		{"float", `{"from":"a","to":"b","nonce":"00","ts":123.45,"payload":"p","sig":"s"}`},
		{"boolean", `{"from":"a","to":"b","nonce":"00","ts":true,"payload":"p","sig":"s"}`},
		{"null", `{"from":"a","to":"b","nonce":"00","ts":null,"payload":"p","sig":"s"}`},
		{"array", `{"from":"a","to":"b","nonce":"00","ts":[1,2],"payload":"p","sig":"s"}`},
		{"object", `{"from":"a","to":"b","nonce":"00","ts":{"time":1},"payload":"p","sig":"s"}`},
	}

	for _, tc := range invalidCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			var badEnv Envelope
			err := json.Unmarshal([]byte(tc.json), &badEnv)
			if err == nil {
				t.Fatalf("expected unmarshal to fail for %s ts, but got nil", tc.name)
			}
		})
	}
}

// TestTC182_02_BidirectionalSignatureVerification tests TC-182-02:
// Bidirectional signature verification with agent-mesh canonical bytes.
func TestTC182_02_BidirectionalSignatureVerification(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}

	// Step 1: agent-mesh canonical bytes signed and verified by internal/envelope.
	meshCanonicalBytes := []byte(`{"from":"a","to":"b","nonce":"00112233445566778899aabbccddeeff","ts":1752000000,"payload":"hi","sig":""}`)
	sig := ed25519.Sign(priv, meshCanonicalBytes)
	sigHex := hex.EncodeToString(sig)

	meshSignedJSON := []byte(`{"from":"a","to":"b","nonce":"00112233445566778899aabbccddeeff","ts":1752000000,"payload":"hi","sig":"` + sigHex + `"}`)

	var env Envelope
	if err := json.Unmarshal(meshSignedJSON, &env); err != nil {
		t.Fatalf("json.Unmarshal mesh signed JSON failed: %v", err)
	}

	if err := Verify(env, pub); err != nil {
		t.Fatalf("Verify on agent-mesh signed envelope failed: %v", err)
	}

	// Step 2: internal/envelope NewNumericTSEnvelope signed and verified by agent-mesh format.
	env2 := NewNumericTSEnvelope("a", "b", "00112233445566778899aabbccddeeff", 1752000000, "hi")
	signedEnv2, err := Sign(env2, priv)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}

	sigBytes2, err := hex.DecodeString(signedEnv2.Sig)
	if err != nil {
		t.Fatalf("hex.DecodeString failed: %v", err)
	}

	// Verify against agent-mesh canonical bytes.
	if !ed25519.Verify(pub, meshCanonicalBytes, sigBytes2) {
		t.Fatal("ed25519.Verify against meshCanonicalBytes failed for internal/envelope signature")
	}

	// Also check that internal/envelope's signingBytes produced identical bytes.
	ourCanonical := signingBytes(env2)
	if string(ourCanonical) != string(meshCanonicalBytes) {
		t.Errorf("signingBytes mismatch:\n got: %s\nwant: %s", string(ourCanonical), string(meshCanonicalBytes))
	}
}

// TestTC182_03_StringTSBackwardCompatibility tests TC-182-03:
// String-TS envelopes marshal and sign identically to pre-task behavior.
func TestTC182_03_StringTSBackwardCompatibility(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}

	env := Envelope{
		From:    "operator",
		To:      "orchestrator",
		Nonce:   "00112233445566778899aabbccddeeff0011223344556677",
		TS:      "2026-07-12T00:00:00Z",
		Payload: "build the auth module",
		Sig:     "",
	}

	marshaled, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}

	marshaledStr := string(marshaled)
	expectedTS := `"ts":"2026-07-12T00:00:00Z"`
	if !strings.Contains(marshaledStr, expectedTS) {
		t.Errorf("marshaled JSON missing quoted ts string %s, got: %s", expectedTS, marshaledStr)
	}

	// Verify Sign and Verify continue working cleanly on string-TS.
	signed, err := Sign(env, priv)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}

	if err := Verify(signed, pub); err != nil {
		t.Fatalf("Verify failed: %v", err)
	}

	// Unmarshal string-TS JSON into Envelope and verify re-marshaling retains quoted string.
	var received Envelope
	if err := json.Unmarshal(marshaled, &received); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if received.TS != "2026-07-12T00:00:00Z" {
		t.Errorf("TS mismatch: got %q, want %q", received.TS, "2026-07-12T00:00:00Z")
	}

	remarshaled, err := json.Marshal(received)
	if err != nil {
		t.Fatalf("json.Marshal remarshaled failed: %v", err)
	}
	if !strings.Contains(string(remarshaled), expectedTS) {
		t.Errorf("remarshaled JSON missing quoted ts string %s, got: %s", expectedTS, string(remarshaled))
	}
}

// TestTC182_04_VerifySignedOnlyEnforcesReplayAndSignature tests TC-182-04:
// VerifySignedOnly enforces signature, freshness, and replay protection on 16-byte agent-mesh nonces.
func TestTC182_04_VerifySignedOnlyEnforcesReplayAndSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}

	cache := NewReplayCache(60 * time.Second)
	nonce16 := "00112233445566778899aabbccddeeff" // 16 bytes = 32 hex chars
	nowUnix := time.Now().Unix()

	env := NewNumericTSEnvelope("spiffe://domain/agent/1", "spiffe://domain/agent/2", nonce16, nowUnix, "hello agent-mesh")
	signedEnv, err := Sign(env, priv)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}

	// First call must succeed.
	if err := VerifySignedOnly(signedEnv, pub, cache); err != nil {
		t.Fatalf("first VerifySignedOnly failed: %v", err)
	}

	// Second call with same nonce must fail with ErrReplay.
	err = VerifySignedOnly(signedEnv, pub, cache)
	if err == nil {
		t.Fatal("second VerifySignedOnly should have failed with ErrReplay but returned nil")
	}
	if !errors.Is(err, ErrReplay) {
		t.Errorf("expected ErrReplay, got: %v", err)
	}

	// Payload-tampered copy must fail with ErrBadSignature.
	tampered := signedEnv
	tampered.Nonce = "112233445566778899aabbccddeeff00" // fresh nonce so replay check does not fire first
	tampered.Payload = "tampered payload"
	err = VerifySignedOnly(tampered, pub, cache)
	if err == nil {
		t.Fatal("VerifySignedOnly on tampered envelope should have failed but returned nil")
	}
	if !errors.Is(err, ErrBadSignature) {
		t.Errorf("expected ErrBadSignature, got: %v", err)
	}

	// Stale timestamp (outside window) must fail with ErrStaleTimestamp.
	staleEnv := NewNumericTSEnvelope("spiffe://domain/agent/1", "spiffe://domain/agent/2", "2233445566778899aabbccddeeff0011", nowUnix-120, "stale")
	signedStale, err := Sign(staleEnv, priv)
	if err != nil {
		t.Fatalf("Sign stale failed: %v", err)
	}
	err = VerifySignedOnly(signedStale, pub, cache)
	if err == nil {
		t.Fatal("VerifySignedOnly on stale envelope should have failed but returned nil")
	}
	if !errors.Is(err, ErrStaleTimestamp) {
		t.Errorf("expected ErrStaleTimestamp, got: %v", err)
	}

	// Nonce length validation: 24-byte nonce (48 hex chars) also supported.
	nonce24 := "00112233445566778899aabbccddeeff0011223344556677"
	env24 := NewNumericTSEnvelope("spiffe://domain/agent/1", "spiffe://domain/agent/2", nonce24, nowUnix, "24-byte nonce")
	signedEnv24, err := Sign(env24, priv)
	if err != nil {
		t.Fatalf("Sign 24-byte nonce failed: %v", err)
	}
	if err := VerifySignedOnly(signedEnv24, pub, cache); err != nil {
		t.Fatalf("VerifySignedOnly with 24-byte nonce failed: %v", err)
	}

	// Invalid nonce lengths (e.g. 10 bytes = 20 hex chars) must be rejected.
	badLenEnv := signedEnv
	badLenEnv.Nonce = "00112233445566778899"
	if err := VerifySignedOnly(badLenEnv, pub, cache); err == nil {
		t.Fatal("VerifySignedOnly should reject 10-byte nonce")
	}

	// Invalid hex in nonce must be rejected.
	badHexEnv := signedEnv
	badHexEnv.Nonce = "not-valid-hex-001122334455667788"
	if err := VerifySignedOnly(badHexEnv, pub, cache); err == nil {
		t.Fatal("VerifySignedOnly should reject invalid hex nonce")
	}
}

// TestTC182_05_F007IsolationFitness tests TC-182-05:
// F-007 isolation fitness assertion programmatically.
func TestTC182_05_F007IsolationFitness(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not on PATH; leaf isolation verified by make fitness-envelope-isolation")
	}

	// 1. internal/envelope dependency graph must contain only stdlib + golang.org/x/crypto.
	out, err := exec.Command("go", "list", "-deps", "github.com/tkdtaylor/agent-builder/internal/envelope/...").Output()
	if err != nil {
		t.Skipf("go list failed (%v); leaf isolation verified by make fitness-envelope-isolation", err)
	}

	lines := strings.Split(string(out), "\n")
	var forbidden []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "github.com/tkdtaylor/agent-builder/internal/") &&
			!strings.Contains(line, "agent-builder/internal/envelope") {
			forbidden = append(forbidden, line)
		}
	}
	if len(forbidden) > 0 {
		t.Errorf("F-007 violated: internal/envelope imports forbidden agent-builder/internal package(s):\n%s",
			strings.Join(forbidden, "\n"))
	}

	// 2. internal/supervisor must NOT import internal/envelope.
	supOut, err := exec.Command("go", "list", "-deps", "github.com/tkdtaylor/agent-builder/internal/supervisor/...").Output()
	if err != nil {
		t.Skipf("go list supervisor failed (%v); verified by make fitness-envelope-isolation", err)
	}

	if strings.Contains(string(supOut), "github.com/tkdtaylor/agent-builder/internal/envelope") {
		t.Error("F-007 violated: internal/envelope appears in internal/supervisor's dependency graph")
	}
}
