package envelope

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestTC196_02_SignMeshCompatibleRFC3339AndJCSNoHTMLEscape tests TC-196-02:
// (a) SignMeshCompatible converts RFC3339 TS to integer JSON "ts" and signs
// canonical JCS bytes without HTML escaping (<, >, &).
// (b) VerifySignedOnly verifies raw JCS bytes containing literal <, >, & and
// integer "ts" signed by a non-Go agent-mesh peer.
func TestTC196_02_SignMeshCompatibleRFC3339AndJCSNoHTMLEscape(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}

	// Part (a): SignMeshCompatible with NowRFC3339() and <, >, & characters.
	nonceHex := "00112233445566778899aabbccddeeff"
	rfcTS := NowRFC3339()
	parsedTS, err := time.Parse(time.RFC3339, rfcTS)
	if err != nil {
		t.Fatalf("time.Parse RFC3339 failed: %v", err)
	}
	wantUnix := parsedTS.Unix()

	env := Envelope{
		TS:      rfcTS,
		From:    "agent<a>",
		To:      "mesh&peer",
		Nonce:   nonceHex,
		Payload: "x<y>z",
	}

	signed, err := SignMeshCompatible(env, priv)
	if err != nil {
		t.Fatalf("TC-196-02 SignMeshCompatible failed: %v", err)
	}

	rawJSON, err := signed.MarshalJSON()
	if err != nil {
		t.Fatalf("TC-196-02 signed.MarshalJSON failed: %v", err)
	}
	rawStr := string(rawJSON)
	wantTSField := fmt.Sprintf(`"ts":%d`, wantUnix)
	if !strings.Contains(rawStr, wantTSField) {
		t.Fatalf("TC-196-02 marshaled JSON missing unquoted integer %s, got: %s", wantTSField, rawStr)
	}
	if strings.Contains(rawStr, `"ts":"`) {
		t.Fatalf("TC-196-02 marshaled JSON emitted quoted string ts: %s", rawStr)
	}
	if strings.Contains(rawStr, `\u003c`) || strings.Contains(rawStr, `\u003e`) || strings.Contains(rawStr, `\u0026`) {
		t.Fatalf("TC-196-02 MarshalJSON escaped HTML characters: %s", rawStr)
	}

	// Standard json.Marshal must also emit unquoted integer "ts".
	stdMarshaled, err := json.Marshal(signed)
	if err != nil {
		t.Fatalf("TC-196-02 json.Marshal failed: %v", err)
	}
	if !strings.Contains(string(stdMarshaled), wantTSField) {
		t.Fatalf("TC-196-02 json.Marshal missing unquoted integer %s, got: %s", wantTSField, string(stdMarshaled))
	}

	// Confirm the Ed25519 signature matches raw non-HTML-escaped JCS bytes for non-Go peers.
	expectedJCS := []byte(fmt.Sprintf(
		`{"from":"agent<a>","to":"mesh&peer","nonce":%q,"ts":%d,"payload":"x<y>z","sig":""}`,
		nonceHex, wantUnix,
	))
	sigBytes, err := hex.DecodeString(signed.Sig)
	if err != nil {
		t.Fatalf("hex.DecodeString failed: %v", err)
	}
	if !ed25519.Verify(pub, expectedJCS, sigBytes) {
		t.Fatalf("TC-196-02 signature did not verify against unescaped JCS bytes: %s", string(expectedJCS))
	}

	// Also check WithNumericTS converts RFC3339 timestamps directly.
	converted := WithNumericTS(env)
	convertedBytes, err := converted.MarshalJSON()
	if err != nil {
		t.Fatalf("WithNumericTS MarshalJSON failed: %v", err)
	}
	if !strings.Contains(string(convertedBytes), wantTSField) {
		t.Fatalf("TC-196-02 WithNumericTS missing %s, got: %s", wantTSField, string(convertedBytes))
	}

	// Part (b): Simulated non-Go agent-mesh peer signing raw JCS bytes containing
	// literal <, >, & and integer "ts": 1752000000, verified by VerifySignedOnly.
	const fixedUnix int64 = 1752000000
	peerNonceFixed := "112233445566778899aabbccddeeff00"
	peerCanonicalFixed := []byte(fmt.Sprintf(
		`{"from":"agent<a>","to":"mesh&peer","nonce":%q,"ts":%d,"payload":"x<y>z","sig":""}`,
		peerNonceFixed, fixedUnix,
	))
	peerSigFixed := hex.EncodeToString(ed25519.Sign(priv, peerCanonicalFixed))
	peerWireFixed := []byte(fmt.Sprintf(
		`{"from":"agent<a>","to":"mesh&peer","nonce":%q,"ts":%d,"payload":"x<y>z","sig":%q}`,
		peerNonceFixed, fixedUnix, peerSigFixed,
	))

	var peerEnvFixed Envelope
	if err := json.Unmarshal(peerWireFixed, &peerEnvFixed); err != nil {
		t.Fatalf("TC-196-02 json.Unmarshal peer envelope failed: %v", err)
	}
	// Use a wide window so fixed timestamp 1752000000 is within freshness bounds regardless of wall clock.
	wideCache := NewReplayCache(10 * 365 * 24 * time.Hour)
	if err := VerifySignedOnly(peerEnvFixed, pub, wideCache); err != nil {
		t.Fatalf("TC-196-02 VerifySignedOnly failed on non-Go JCS bytes (ts=1752000000): %v", err)
	}

	// Also verify with a default 60s ReplayCache and current Unix timestamp.
	nowUnix := time.Now().Unix()
	peerNonceNow := "2233445566778899aabbccddeeff0011"
	peerCanonicalNow := []byte(fmt.Sprintf(
		`{"from":"agent<a>","to":"mesh&peer","nonce":%q,"ts":%d,"payload":"x<y>z","sig":""}`,
		peerNonceNow, nowUnix,
	))
	peerSigNow := hex.EncodeToString(ed25519.Sign(priv, peerCanonicalNow))
	peerWireNow := []byte(fmt.Sprintf(
		`{"from":"agent<a>","to":"mesh&peer","nonce":%q,"ts":%d,"payload":"x<y>z","sig":%q}`,
		peerNonceNow, nowUnix, peerSigNow,
	))

	var peerEnvNow Envelope
	if err := json.Unmarshal(peerWireNow, &peerEnvNow); err != nil {
		t.Fatalf("TC-196-02 json.Unmarshal fresh peer envelope failed: %v", err)
	}
	if err := VerifySignedOnly(peerEnvNow, pub, NewReplayCache(60*time.Second)); err != nil {
		t.Fatalf("TC-196-02 VerifySignedOnly failed on fresh non-Go JCS bytes: %v", err)
	}
}
