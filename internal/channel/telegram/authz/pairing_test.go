package authz

import (
	"path/filepath"
	"testing"
)

// pairingStore builds a store with the given raw IDs pre-approved.
func pairingStore(t *testing.T, ids ...string) *Store {
	t.Helper()
	s := NewStore(filepath.Join(t.TempDir(), "approved.json"))
	for _, id := range ids {
		if err := s.Add(id); err != nil {
			t.Fatalf("Add(%s): %v", id, err)
		}
	}
	return s
}

// parseApproveDeny structural-grammar coverage (REQ-190-03): pairing commands require
// the explicit 3-token "pair approve <numeric-id>" / "pair deny <numeric-id>" prefix so
// goal/sub-goal "approve 183" / "deny" messages are never intercepted by pairing.
func TestParseApproveDeny_Grammar(t *testing.T) {
	cases := []struct {
		text    string
		isVerb  bool
		deny    bool
		validID bool
		id      int64
	}{
		{"pair approve 77", true, false, true, 77},
		{"pair deny 77", true, true, true, 77},
		{"PAIR APPROVE 042", true, false, true, 42},
		{"Pair Deny 99", true, true, true, 99},
		{"pair", true, false, false, 0},
		{"pair status 77", true, false, false, 0},
		{"pair approve", true, false, false, 0},
		{"pair deny", true, true, false, 0},
		{"pair approve foo", true, false, false, 0},
		{"pair approve 77 please", true, false, false, 0},
		{"approve 77", false, false, false, 0},
		{"deny 77", false, false, false, 0},
		{"approve", false, false, false, 0},
		{"deny", false, false, false, 0},
		{"approve of this plan", false, false, false, 0},
		{"status 77", false, false, false, 0},
		{"build me a thing", false, false, false, 0},
		{"", false, false, false, 0},
	}
	for _, tc := range cases {
		g := parseApproveDeny(tc.text)
		if g.isVerb != tc.isVerb || g.deny != tc.deny || g.validID != tc.validID || (tc.validID && g.id != tc.id) {
			t.Errorf("parseApproveDeny(%q) = %+v, want isVerb=%v deny=%v validID=%v id=%d",
				tc.text, g, tc.isVerb, tc.deny, tc.validID, tc.id)
		}
	}
}

// TC-152-05 core (LOAD-BEARING at the decision seam): a stranger's "pair approve <own-id>"
// must NOT be an approve action - it is Pending. This is the anti-self-approval gate.
func TestDecidePairing_StrangerCannotSelfApprove(t *testing.T) {
	store := pairingStore(t) // empty - 77 is unknown
	const owner = int64(1)

	d := DecidePairing("77", owner, "pair approve 77", store)
	if d.Action != ActionPairingPending {
		t.Fatalf("stranger pair approve<own-id> action = %v, want ActionPairingPending (owner gate must hold)", d.Action)
	}
	if d.Reason != ReasonPairingRequest {
		t.Errorf("stranger pair approve<own-id> reason = %q, want %q", d.Reason, ReasonPairingRequest)
	}
	if d := DecidePairing("77", owner, "pair deny 77", store); d.Action != ActionPairingPending {
		t.Errorf("stranger pair deny<own-id> action = %v, want ActionPairingPending", d.Action)
	}
	if d := DecidePairing("1", owner, "pair approve 77", store); d.Action != ActionPairingApprove || d.TargetID != 77 {
		t.Errorf("owner pair approve 77 = %+v, want {ActionPairingApprove, target 77}", d)
	}
}

// Owner pair approve/deny/malformed precedence, and owner's ordinary commands (including
// plan/sub-goal "approve 183" / "deny") fall straight through without pairing interception.
func TestDecidePairing_OwnerBranches(t *testing.T) {
	store := pairingStore(t)
	const owner = int64(1)

	if d := DecidePairing("1", owner, "pair approve 77", store); d.Action != ActionPairingApprove || d.TargetID != 77 || d.Reason != ReasonPairingApproved {
		t.Errorf("owner pair approve = %+v, want {ActionPairingApprove, 77, pairing_approved}", d)
	}
	if d := DecidePairing("1", owner, "pair deny 77", store); d.Action != ActionPairingDeny || d.TargetID != 77 || d.Reason != ReasonPairingDenied {
		t.Errorf("owner pair deny = %+v, want {ActionPairingDeny, 77, pairing_denied}", d)
	}
	for _, bad := range []string{"pair", "pair foo", "pair approve", "pair approve foo", "pair deny", "pair deny xyz"} {
		if d := DecidePairing("1", owner, bad, store); d.Action != ActionPairingMalformed || d.Reason != ReasonPairingMalformed {
			t.Errorf("owner malformed %q = %+v, want {ActionPairingMalformed, pairing_malformed}", bad, d)
		}
	}
	// Owner's ordinary (non-"pair") command falls through - NOT intercepted. The
	// owner is not pre-approved here, so it hits Pending (owner identity alone != approved).
	if d := DecidePairing("1", owner, "status", store); d.Action != ActionPairingPending {
		t.Errorf("owner ordinary 'status' (unapproved) = %v, want ActionPairingPending (not intercepted by grammar)", d.Action)
	}
	// Once owner is seeded in the store (as assembleTelegramInbound does at startup),
	// bare "approve", "approve 183", "deny" pass straight through as ActionAcceptPlaintext.
	approvedOwnerStore := pairingStore(t, "1")
	for _, goalCmd := range []string{"approve", "approve 183", "deny", "deny 183", "approve of this plan"} {
		if d := DecidePairing("1", owner, goalCmd, approvedOwnerStore); d.Action != ActionAcceptPlaintext {
			t.Errorf("seeded owner %q = %v, want ActionAcceptPlaintext (must not collide with pairing)", goalCmd, d.Action)
		}
	}
}

// An already-approved sender (including the owner once approved) gets the normal
// plaintext path, bypassing the pairing machinery.
func TestDecidePairing_ApprovedSenderAcceptsPlaintext(t *testing.T) {
	store := pairingStore(t, "77")
	const owner = int64(1)

	if d := DecidePairing("77", owner, "status", store); d.Action != ActionAcceptPlaintext || d.Reason != ReasonPlaintextAccepted {
		t.Errorf("approved sender = %+v, want {ActionAcceptPlaintext, plaintext_accepted}", d)
	}
	store2 := pairingStore(t, "042")
	if d := DecidePairing("42", owner, "status", store2); d.Action != ActionAcceptPlaintext {
		t.Errorf("approved cross-format sender = %v, want ActionAcceptPlaintext", d.Action)
	}
}

// A nil store defensively routes every sender to Pending (no one approved), and a
// malformed sender ID (non-numeric) can never be the owner.
func TestDecidePairing_Defensive(t *testing.T) {
	const owner = int64(1)
	if d := DecidePairing("77", owner, "status", nil); d.Action != ActionPairingPending {
		t.Errorf("nil-store unknown sender = %v, want ActionPairingPending", d.Action)
	}
	if d := DecidePairing("not-a-number", owner, "pair approve 77", pairingStore(t)); d.Action != ActionPairingPending {
		t.Errorf("malformed sender pair approve = %v, want ActionPairingPending (never owner)", d.Action)
	}
}
