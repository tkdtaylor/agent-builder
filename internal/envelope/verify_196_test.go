package envelope

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestTC196_03_StrictTimestampParsingAndFailClosedNilCache tests TC-196-03:
// (a) VerifyAndOpen and VerifySignedOnly reject trailing-junk timestamps like
// "1752000000junk" with a timestamp parse error.
// (b) Both fail closed without panicking when ReplayCache is nil (including
// with a 10-year-old stale timestamp).
func TestTC196_03_StrictTimestampParsingAndFailClosedNilCache(t *testing.T) {
	signPub, signPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}
	senderXPub, senderXPriv, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair sender failed: %v", err)
	}
	recipXPub, recipXPriv, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair recip failed: %v", err)
	}

	buildSealedSigned := func(ts string) Envelope {
		t.Helper()
		ciphertext, nonce, sealErr := Seal([]byte("secret"), senderXPriv, recipXPub)
		if sealErr != nil {
			t.Fatalf("Seal failed: %v", sealErr)
		}
		raw := Envelope{
			From:    "orchestrator",
			To:      "operator",
			Nonce:   hex.EncodeToString(nonce[:]),
			TS:      ts,
			Payload: hex.EncodeToString(ciphertext),
		}
		signed, signErr := Sign(raw, signPriv)
		if signErr != nil {
			t.Fatalf("Sign failed: %v", signErr)
		}
		return signed
	}

	buildSignedOnly := func(ts string) Envelope {
		t.Helper()
		nonce, nonceErr := GenerateNonce()
		if nonceErr != nil {
			t.Fatalf("GenerateNonce failed: %v", nonceErr)
		}
		raw := Envelope{
			From:    "peer-a",
			To:      "peer-b",
			Nonce:   nonce,
			TS:      ts,
			Payload: "signed-payload",
		}
		signed, signErr := Sign(raw, signPriv)
		if signErr != nil {
			t.Fatalf("Sign failed: %v", signErr)
		}
		return signed
	}

	// Part (a): Reject trailing-junk Unix timestamp "1752000000junk".
	cache := NewReplayCache(10 * 365 * 24 * time.Hour)
	junkSealed := buildSealedSigned("1752000000junk")
	if _, err := VerifyAndOpen(junkSealed, signPub, cache, recipXPriv, senderXPub); err == nil {
		t.Fatal("TC-196-03 VerifyAndOpen accepted trailing-junk timestamp, want error")
	} else if !strings.Contains(err.Error(), "invalid timestamp format") {
		t.Fatalf("TC-196-03 VerifyAndOpen error = %v, want invalid timestamp format", err)
	}

	junkSigned := buildSignedOnly("1752000000junk")
	if err := VerifySignedOnly(junkSigned, signPub, cache); err == nil {
		t.Fatal("TC-196-03 VerifySignedOnly accepted trailing-junk timestamp, want error")
	} else if !strings.Contains(err.Error(), "invalid timestamp format") {
		t.Fatalf("TC-196-03 VerifySignedOnly error = %v, want invalid timestamp format", err)
	}

	// Part (b): Fail closed without panic when cache == nil (fresh and 10-year-old stale TS).
	staleTS := time.Now().UTC().Add(-10 * 365 * 24 * time.Hour).Format(time.RFC3339)
	for _, tc := range []struct {
		name string
		ts   string
	}{
		{"fresh_ts", NowRFC3339()},
		{"ten_year_stale_ts", staleTS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("TC-196-03 panic on nil ReplayCache (%s): %v", tc.name, r)
				}
			}()

			sealedEnv := buildSealedSigned(tc.ts)
			_, openErr := VerifyAndOpen(sealedEnv, signPub, nil, recipXPriv, senderXPub)
			if openErr == nil {
				t.Fatalf("TC-196-03 VerifyAndOpen (%s) succeeded with nil cache, want fail-closed error", tc.name)
			}
			if !errors.Is(openErr, ErrNilReplayCache) {
				t.Fatalf("TC-196-03 VerifyAndOpen (%s) error = %v, want ErrNilReplayCache", tc.name, openErr)
			}

			signedEnv := buildSignedOnly(tc.ts)
			verifyErr := VerifySignedOnly(signedEnv, signPub, nil)
			if verifyErr == nil {
				t.Fatalf("TC-196-03 VerifySignedOnly (%s) succeeded with nil cache, want fail-closed error", tc.name)
			}
			if !errors.Is(verifyErr, ErrNilReplayCache) {
				t.Fatalf("TC-196-03 VerifySignedOnly (%s) error = %v, want ErrNilReplayCache", tc.name, verifyErr)
			}
		})
	}
}
