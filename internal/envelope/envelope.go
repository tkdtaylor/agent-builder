// Package envelope provides cryptographic primitives for agent-mesh-compatible
// message signing, encryption, and replay prevention.
//
// # MANDATORY ORDERING FOR INBOUND MESSAGES
//
// When processing inbound envelopes, the following order MUST be observed:
//
//  1. Verify(env, senderPub) - reject forged/tampered signatures before any decryption
//  2. ReplayCache.Check(env.Nonce, env.TS) - reject stale/replayed messages
//  3. Open(ciphertext, nonce, recipPriv, senderPub) - decrypt only after authenticity is proven
//
// WHY THIS ORDER:
// - Never decrypt unverified input: a forged ciphertext could exploit the AEAD implementation
// - Verify is cheap (~100ns); replay check is fast (hash lookup); decrypt is expensive (~1us)
// - This prevents an attacker from triggering decryption cost amplification
//
// CONVENIENCE: Call VerifyAndOpen(env, signPub, cache, recipPriv, senderPub) for the safe path
// that enforces this ordering and returns plaintext in one call.
//
// # NONCE MANAGEMENT
//
// For SEALED (confidential) envelopes: the nonce returned by Seal() is authoritative and
// MUST be placed in Envelope.Nonce before signing. The same nonce value is used for both
// AEAD (encryption/decryption) and replay prevention.
//
// For signing-only (authenticity) envelopes: call GenerateNonce() to create a fresh nonce
// for the Nonce field before signing.
package envelope

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Sentinel errors for classification of envelope verification failures.
// These are exported so that consumers can use errors.Is() to determine
// the specific reason an envelope was rejected.
var (
	ErrUnknownKey       = errors.New("unknown_key")
	ErrBadSignature     = errors.New("bad_signature")
	ErrReplay           = errors.New("replay")
	ErrReplayedNonce    = ErrReplay
	ErrStaleTimestamp   = errors.New("stale_timestamp")
	ErrDecryptionFailed = errors.New("decryption_failed")
	ErrNilReplayCache   = errors.New("nil_replay_cache")
)

// Envelope is the agent-mesh-compatible wire format for signed/encrypted messages.
// It carries sender identity, recipient, a nonce for replay prevention, a timestamp,
// the payload (plaintext or ciphertext), and an Ed25519 signature over the canonical
// body (signingBytes).
type Envelope struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Nonce     string `json:"nonce"`   // 24-byte random value, hex-encoded (or 16-byte for agent-mesh)
	TS        string `json:"ts"`      // RFC3339 or Unix timestamp
	Payload   string `json:"payload"` // hex-encoded ciphertext or plaintext
	Sig       string `json:"sig"`     // hex-encoded Ed25519 signature
	numericTS bool
}

func parseNumericTS(raw string) (int64, error) {
	if raw == "" {
		return 0, errors.New("empty timestamp")
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return n, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.Unix(), nil
	}
	return 0, fmt.Errorf("expected Unix integer or RFC3339 timestamp, got %q", raw)
}

// NewNumericTSEnvelope constructs an Envelope with a numeric (Unix integer) timestamp,
// matching agent-mesh's wire format.
func NewNumericTSEnvelope(from, to, nonce string, tsUnix int64, payload string) Envelope {
	return Envelope{
		From:      from,
		To:        to,
		Nonce:     nonce,
		TS:        strconv.FormatInt(tsUnix, 10),
		Payload:   payload,
		numericTS: true,
	}
}

// WithNumericTS returns a copy of env marked to marshal ts as a JSON integer.
// If env.TS is formatted as RFC3339, it is converted to Unix integer seconds.
func WithNumericTS(env Envelope) Envelope {
	env.numericTS = true
	if unixTS, err := parseNumericTS(env.TS); err == nil {
		env.TS = strconv.FormatInt(unixTS, 10)
	}
	return env
}

// SignMeshCompatible signs an envelope ensuring numeric ts serialization.
// If env.TS is formatted as RFC3339, it is converted to Unix integer seconds
// before canonicalization and signing.
func SignMeshCompatible(env Envelope, priv ed25519.PrivateKey) (Envelope, error) {
	unixTS, err := parseNumericTS(env.TS)
	if err != nil {
		return Envelope{}, fmt.Errorf("invalid timestamp for mesh envelope: %w", err)
	}
	env.TS = strconv.FormatInt(unixTS, 10)
	env.numericTS = true
	return Sign(env, priv)
}

type numericEnvelopeWire struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Nonce   string `json:"nonce"`
	TS      int64  `json:"ts"`
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

type stringEnvelopeWire struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Nonce   string `json:"nonce"`
	TS      string `json:"ts"`
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

type rawEnvelopeWire struct {
	From    string          `json:"from"`
	To      string          `json:"to"`
	Nonce   string          `json:"nonce"`
	TS      json.RawMessage `json:"ts"`
	Payload string          `json:"payload"`
	Sig     string          `json:"sig"`
}

func marshalNoEscapeHTML(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return b, nil
}

// MarshalJSON serializes the Envelope without HTML escaping (<, >, &).
// If numericTS is true and TS parses as an int64 or RFC3339 timestamp, ts is
// marshaled as an unquoted JSON integer in the exact field order From, To,
// Nonce, TS, Payload, Sig; otherwise ts is marshaled as a JSON string in the
// same field order.
func (e Envelope) MarshalJSON() ([]byte, error) {
	if e.numericTS {
		if n, err := parseNumericTS(e.TS); err == nil {
			return marshalNoEscapeHTML(numericEnvelopeWire{
				From:    e.From,
				To:      e.To,
				Nonce:   e.Nonce,
				TS:      n,
				Payload: e.Payload,
				Sig:     e.Sig,
			})
		}
	}
	return marshalNoEscapeHTML(stringEnvelopeWire{
		From:    e.From,
		To:      e.To,
		Nonce:   e.Nonce,
		TS:      e.TS,
		Payload: e.Payload,
		Sig:     e.Sig,
	})
}

// UnmarshalJSON deserializes an Envelope. It decodes from, to, nonce, ts, payload,
// and sig. For ts, it accepts either a JSON string (e.g. "2026-07-12T00:00:00Z"
// or "1752000000", setting numericTS = false) or a JSON integer (int64, setting
// TS = strconv.FormatInt(n, 10) and numericTS = true). Any other JSON token type
// for ts is rejected.
func (e *Envelope) UnmarshalJSON(data []byte) error {
	var raw rawEnvelopeWire
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	trimmedTS := bytes.TrimSpace(raw.TS)
	var ts string
	var numeric bool

	if len(trimmedTS) > 0 {
		if trimmedTS[0] == '"' {
			var s string
			if err := json.Unmarshal(trimmedTS, &s); err != nil {
				return fmt.Errorf("invalid string ts: %w", err)
			}
			ts = s
			numeric = false
		} else {
			n, err := strconv.ParseInt(string(trimmedTS), 10, 64)
			if err != nil {
				return fmt.Errorf("invalid type for ts: expected string or integer, got %s: %w", string(trimmedTS), err)
			}
			ts = strconv.FormatInt(n, 10)
			numeric = true
		}
	}

	*e = Envelope{
		From:      raw.From,
		To:        raw.To,
		Nonce:     raw.Nonce,
		TS:        ts,
		Payload:   raw.Payload,
		Sig:       raw.Sig,
		numericTS: numeric,
	}
	return nil
}

// Sign computes an Ed25519 signature over the canonical signingBytes and populates
// the Sig field. It returns the signed Envelope (with the original fields intact)
// or an error if signing fails (e.g., invalid key format).
func Sign(env Envelope, priv ed25519.PrivateKey) (Envelope, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return Envelope{}, fmt.Errorf("invalid private key size: expected %d, got %d", ed25519.PrivateKeySize, len(priv))
	}

	// Compute the canonical signing body (all fields except Sig).
	canonical := signingBytes(env)

	// Sign with the Ed25519 private key.
	sig := ed25519.Sign(priv, canonical)

	// Populate the Sig field with hex encoding.
	env.Sig = hex.EncodeToString(sig)
	return env, nil
}

// Verify checks the Ed25519 signature against the provided public key.
// Returns nil if the signature is valid; returns a wrapped sentinel error for unknown key,
// bad signature, or other failures.
func Verify(env Envelope, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("invalid public key size: %w", ErrUnknownKey)
	}

	// Decode the signature from hex.
	sig, err := hex.DecodeString(env.Sig)
	if err != nil {
		return fmt.Errorf("invalid hex encoding: %w", ErrBadSignature)
	}

	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("invalid signature size: expected %d, got %d: %w", ed25519.SignatureSize, len(sig), ErrBadSignature)
	}

	// Compute the canonical signing body (reconstructed from the envelope without Sig).
	canonical := signingBytes(env)

	// Verify the signature.
	if !ed25519.Verify(pub, canonical, sig) {
		return fmt.Errorf("verification failed: %w", ErrBadSignature)
	}

	return nil
}

// signingBytes returns the canonical form of the Envelope that is signed.
// It mirrors agent-mesh's canonicalization: JSON marshalling of the Envelope
// with Sig set to empty string. The struct field order (From, To, Nonce, TS,
// Payload, Sig) ensures the marshalled bytes are deterministic and byte-identical
// to agent-mesh for the same field values, restoring wire interoperability.
// Using canonical JSON prevents field-confusion attacks (e.g., payloads
// containing the field separator character).
func signingBytes(env Envelope) []byte {
	// Marshal with Sig empty using non-HTML-escaped canonical JSON so <, >, &
	// match RFC 8785 JCS across non-Go agent-mesh peers.
	body := Envelope{
		From:      env.From,
		To:        env.To,
		Nonce:     env.Nonce,
		TS:        env.TS,
		Payload:   env.Payload,
		Sig:       "",
		numericTS: env.numericTS,
	}
	b, _ := body.MarshalJSON()
	return b
}

// GenerateNonce generates a 24-byte cryptographically random nonce for AEAD,
// returning it as a hex-encoded string suitable for the Nonce field.
func GenerateNonce() (string, error) {
	nonce := make([]byte, 24)
	_, err := rand.Read(nonce)
	if err != nil {
		return "", fmt.Errorf("failed to generate nonce: %w", err)
	}
	return hex.EncodeToString(nonce), nil
}

// NowRFC3339 returns the current time formatted as RFC3339, suitable for the TS field.
func NowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}

func parseEnvelopeTimestamp(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return ts.UTC(), nil
	}
	ts64, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(ts64, 0).UTC(), nil
}

// VerifyAndOpen is a convenience function that enforces the MANDATORY ordering for inbound
// messages: Verify signature -> Check replay cache -> Open (decrypt). Returns the decrypted
// plaintext or an error if any step fails.
//
// This makes the safe path the easy path for task 080/083 consumers.
// Errors are wrapped with sentinel errors so callers can use errors.Is() for classification.
func VerifyAndOpen(env Envelope, signPub ed25519.PublicKey, cache *ReplayCache, recipX25519Priv [32]byte, senderX25519Pub [32]byte) ([]byte, error) {
	// Step 1: Verify signature (cheap, rejects forgeries before decryption)
	if err := Verify(env, signPub); err != nil {
		return nil, fmt.Errorf("verify failed: %w", err)
	}

	// Decode the nonce from hex for replay check and decryption
	nonceBytes, err := hex.DecodeString(env.Nonce)
	if err != nil {
		return nil, fmt.Errorf("invalid nonce hex: %w", err)
	}
	if len(nonceBytes) != 24 {
		return nil, fmt.Errorf("nonce must be 24 bytes, got %d", len(nonceBytes))
	}
	var nonce [24]byte
	copy(nonce[:], nonceBytes)

	// Parse timestamp strictly (RFC3339 or base-10 Unix integer seconds)
	ts, err := parseEnvelopeTimestamp(env.TS)
	if err != nil {
		return nil, fmt.Errorf("invalid timestamp format: %w", err)
	}

	// Step 2: Check replay cache (fail closed when cache is nil)
	if cache == nil {
		return nil, fmt.Errorf("replay check failed: %w", ErrNilReplayCache)
	}
	if err := cache.Check(env.Nonce, ts); err != nil {
		return nil, fmt.Errorf("replay check failed: %w", err)
	}

	// Step 3: Open (decrypt) - only after authenticity and freshness are proven
	ciphertext, err := hex.DecodeString(env.Payload)
	if err != nil {
		return nil, fmt.Errorf("invalid payload hex: %w", err)
	}

	plaintext, err := Open(ciphertext, nonce, recipX25519Priv, senderX25519Pub)
	if err != nil {
		return nil, fmt.Errorf("open failed: %w", err)
	}

	return plaintext, nil
}

// VerifySignedOnly verifies signature, nonce hex format, timestamp freshness,
// and replay protection for sign-only envelopes (e.g. from agent-mesh).
// It accepts either 16-byte (agent-mesh) or 24-byte (internal/envelope) hex nonces,
// and fails closed when cache is nil.
func VerifySignedOnly(env Envelope, signPub ed25519.PublicKey, cache *ReplayCache) error {
	// Step 1: Verify signature (cheap, rejects forgeries before replay check)
	if err := Verify(env, signPub); err != nil {
		return fmt.Errorf("verify failed: %w", err)
	}

	// Step 2: Validate nonce hex and length (16 or 24 bytes)
	nonceBytes, err := hex.DecodeString(env.Nonce)
	if err != nil {
		return fmt.Errorf("invalid nonce hex: %w", err)
	}
	if len(nonceBytes) != 16 && len(nonceBytes) != 24 {
		return fmt.Errorf("nonce must be 16 or 24 bytes, got %d", len(nonceBytes))
	}

	// Step 3: Parse timestamp strictly (RFC3339 or base-10 Unix integer seconds)
	ts, err := parseEnvelopeTimestamp(env.TS)
	if err != nil {
		return fmt.Errorf("invalid timestamp format: %w", err)
	}

	// Step 4: Check replay cache (fail closed when cache is nil)
	if cache == nil {
		return fmt.Errorf("replay check failed: %w", ErrNilReplayCache)
	}
	if err := cache.Check(env.Nonce, ts); err != nil {
		return fmt.Errorf("replay check failed: %w", err)
	}

	return nil
}
