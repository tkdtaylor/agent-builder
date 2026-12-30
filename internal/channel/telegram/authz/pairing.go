package authz

import "strings"

// This file adds the pairing-mode decision (ADR 063 Decision 3, updated by task 190
// REQ-190-03): the owner-gated "pair approve <userID>" / "pair deny <userID>" grammar
// and the unknown-sender pending flow. It is a stdlib-only extension of the
// mode-decision seam in decide.go - no supervisor, no crypto.
//
// The load-bearing ordering rule (ADR 063 Decision 3): the owner gate is checked on
// the SENDER-ID IDENTITY first, and only then is the text inspected for the
// "pair approve/deny <id>" grammar. A stranger's "pair approve <own-id>" therefore
// never reaches the grammar branch - it is treated as ordinary unapproved input and
// routed to the pending path. This ordering is the anti-self-approval control.

// Pairing-mode actions extend the base decide.go action set. They are the branches the
// adapter's Next() takes for a pairing-mode update, decided BEFORE deriveMessage.
const (
	// ActionPairingPending: an unknown (unapproved, non-owner) sender in pairing mode.
	// The adapter replies "pending" to the sender, notifies the owner's chat with the
	// "pair approve <id>" / "pair deny <id>" instruction, emits a pairing_request audit
	// event, and derives no supervisor.Message. A stranger's "pair approve <id>" text
	// lands here (owner-gate holds).
	ActionPairingPending Action = iota + 100
	// ActionPairingApprove: the OWNER sent a well-formed "pair approve <numeric-id>".
	// The adapter adds the target ID to the store, persists, audits, confirms to the
	// owner, and derives no message. Decision.TargetID carries the ID to approve.
	ActionPairingApprove
	// ActionPairingDeny: the OWNER sent a well-formed "pair deny <numeric-id>". The
	// adapter audits the denial, confirms to the owner, does NOT mutate the store, and
	// derives no message. Decision.TargetID carries the ID that was denied.
	ActionPairingDeny
	// ActionPairingMalformed: the OWNER sent a "pair ..." command that is not a valid
	// "pair approve <numeric-id>" or "pair deny <numeric-id>". The adapter audits a
	// malformed-grammar event, does NOT mutate the store, and derives no message (it
	// does not fall through to command routing). Messages that do NOT start with "pair"
	// (such as "approve 183" or "deny" for plan/sub-goal approvals) are NOT intercepted
	// here and fall straight through to normal command routing.
	ActionPairingMalformed
)

// Pairing-mode audit reasons (ADR 063 Decision 2: every accept/reject/flow decision is
// audited with a distinct, typed reason). These are Detail.Reason values on the existing
// ActionChannelReject audit action, matching the pattern task 151 established for the
// sender-ID gate - keeping the closed audit enum unchanged while classifying precisely.
const (
	// ReasonPairingRequest classifies an unknown-sender pending request (owner notified).
	ReasonPairingRequest AuditReason = "pairing_request"
	// ReasonPairingApproved classifies an owner-approved sender addition.
	ReasonPairingApproved AuditReason = "pairing_approved"
	// ReasonPairingDenied classifies an owner denial (no store mutation).
	ReasonPairingDenied AuditReason = "pairing_denied"
	// ReasonPairingMalformed classifies an owner "pair ..." command with invalid syntax or ID.
	ReasonPairingMalformed AuditReason = "pairing_malformed"
)

// approveDenyGrammar is the parsed result of an owner "pair approve/deny <id>" attempt.
type approveDenyGrammar struct {
	// isVerb reports whether the text's first token is "pair" (case-insensitive), i.e.
	// the message is addressed to the pairing command namespace. Any message not starting
	// with "pair" (including bare "approve", "approve 183", "deny") has isVerb=false so
	// goal/sub-goal approval replies are never hijacked by sender pairing.
	isVerb bool
	// deny reports whether the sub-verb was "deny" (vs "approve").
	deny bool
	// validID reports whether the sub-verb was "approve"/"deny" and the third token
	// normalized to a canonical numeric ID with no extra trailing tokens.
	validID bool
	// id is the normalized target ID, meaningful only when validID is true.
	id int64
}

// parseApproveDeny inspects text for the 3-token "pair approve <numeric-id>" /
// "pair deny <numeric-id>" grammar (REQ-190-03). Messages whose first token is not
// "pair" (case-insensitive) return isVerb=false and pass straight through to
// deriveMessage without touching the approved-sender store.
func parseApproveDeny(text string) approveDenyGrammar {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "pair") {
		return approveDenyGrammar{}
	}

	g := approveDenyGrammar{isVerb: true}
	if len(fields) < 2 {
		return g
	}
	switch strings.ToLower(fields[1]) {
	case "approve":
		// g.deny remains false
	case "deny":
		g.deny = true
	default:
		return g
	}

	if len(fields) != 3 {
		return g
	}
	id, err := Normalize(fields[2])
	if err != nil {
		return g
	}
	g.validID = true
	g.id = id
	return g
}

// DecidePairing is the pairing-mode decision (ADR 063 Decision 3, REQ-190-03). It gates
// the "pair approve/deny <id>" grammar on the OWNER's sender-ID identity BEFORE inspecting
// the text, then falls through to the ordinary approved/unapproved plaintext decision.
//
// Precedence (the ordering is load-bearing):
//  1. sender == owner AND text starts with "pair" -> Approve / Deny (valid 3-token syntax
//     and numeric ID) or Malformed (missing/unknown sub-verb or non-numeric ID). The
//     owner's "pair ..." command NEVER reaches deriveMessage.
//  2. sender == owner AND text does NOT start with "pair" -> fall through to (3): the
//     owner's ordinary commands ("status", "approve 183", "deny", a new goal) route
//     normally without touching the approved-sender store.
//  3. sender is approved in the store -> ActionAcceptPlaintext (normal task-151 pipeline).
//  4. otherwise (unknown sender, INCLUDING a stranger's "pair approve <id>") ->
//     ActionPairingPending. A stranger's pairing text is ordinary unapproved input;
//     the owner gate in step 1 already excluded it, so it can never self-approve.
func DecidePairing(rawSenderID string, ownerID int64, text string, store *Store) Decision {
	senderID, err := Normalize(rawSenderID)
	isOwner := err == nil && senderID == ownerID

	// (1)/(2) Owner gate FIRST, on identity - before the text is inspected for "pair".
	if isOwner {
		if g := parseApproveDeny(text); g.isVerb {
			if !g.validID {
				return Decision{Action: ActionPairingMalformed, Reason: ReasonPairingMalformed}
			}
			if g.deny {
				return Decision{Action: ActionPairingDeny, Reason: ReasonPairingDenied, TargetID: g.id}
			}
			return Decision{Action: ActionPairingApprove, Reason: ReasonPairingApproved, TargetID: g.id}
		}
		// Owner's non-"pair" text falls through to the normal command path below.
	}

	// (3) Already-approved sender (owner included, once approved) -> normal plaintext path.
	if store != nil {
		approved, cerr := store.Contains(rawSenderID)
		if cerr == nil && approved {
			return Decision{Action: ActionAcceptPlaintext, Reason: ReasonPlaintextAccepted}
		}
	}

	// (4) Unknown sender (or a stranger's "pair approve/deny" text) -> pending/owner-notify flow.
	return Decision{Action: ActionPairingPending, Reason: ReasonPairingRequest}
}
