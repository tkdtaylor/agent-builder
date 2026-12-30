// Package telegram implements a secure inbound and outbound channel via the Telegram Bot API.
// It polls getUpdates, applies envelope verification (Ed25519) and decryption (X25519+AEAD)
// in envelope mode or sender-ID authorization in allowlist/pairing/open modes, routes the
// plaintext through armor.Guard (armor check input), and delivers typed supervisor.Messages
// (new-goal / status / info / cancel / confirm / approve / deny) over supervisor.MessageSource.
//
// Kind/GoalID derivation happens at the adapter edge - after envelope-verify or sender-ID
// authz + armor - on already-trusted plaintext. The control plane only ever sees
// Message.GoalID (ADR 054 section 2).
package telegram

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/channel/telegram/authz"
	"github.com/tkdtaylor/agent-builder/internal/envelope"
	"github.com/tkdtaylor/agent-builder/internal/ingestion"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

const (
	// DefaultPollTimeoutSeconds is the server-side Telegram getUpdates long-poll timeout.
	DefaultPollTimeoutSeconds = 30
	// DefaultHTTPClientTimeout exceeds DefaultPollTimeoutSeconds by 15s of headroom so the
	// client never self-aborts a healthy 30s server-side long-poll prematurely (REQ-190-04).
	DefaultHTTPClientTimeout = 45 * time.Second
)

// Adapter is a Telegram bot adapter that implements supervisor.MessageSource.
type Adapter struct {
	botToken          string
	baseURL           string
	httpClient        *http.Client
	offset            int64
	trustedSigningKey ed25519.PublicKey
	trustedX25519Pub  [32]byte
	orchestratorPriv  [32]byte
	contentGuard      ContentGuard
	replayCache       *envelope.ReplayCache
	auditSink         audit.Sink
	logger            *slog.Logger
	maxBodyBytes      int64
	maxMessageBytes   int64
	guardTimeout      time.Duration

	// ctx is the shutdown-observing context (task 157, task 190). Next() passes ctx to
	// getUpdates via http.NewRequestWithContext so shutdown cancels an in-flight long-poll
	// immediately and returns ok=false cleanly.
	ctx context.Context
	// preCancelledAtInit records whether Config.Ctx was already Done when NewAdapter was
	// called. Pre-cancelled test fixtures intentionally drive exactly one poll batch before
	// waitOrShutdown terminates Next(); active contexts cancel in-flight getUpdates
	// immediately upon cancellation.
	preCancelledAtInit bool
	// pollBackoff is the ctx-aware wait between internal re-poll attempts. Default: 1s.
	pollBackoff time.Duration

	// authMode selects the inbound auth mode (ADR 063). Unset defaults to authz.ModeEnvelope.
	authMode authz.Mode
	// authStore is the persisted approved-sender store consulted in allowlist/pairing modes.
	authStore *authz.Store

	// ownerID is the configured, already-normalized owner sender ID for pairing mode.
	ownerID int64
	// ownerChatID is the raw Telegram chat ID string for pairing owner notifications.
	ownerChatID string
	// notifier sends plaintext pairing messages (pending reply + owner notification).
	notifier PairingNotifier

	// goalCache is the bounded, concurrency-safe (chatID, msgID) -> goalID and
	// goalID -> originating chatID store shared with the outbound Telegram Reporter.
	goalCache *GoalCache
}

// ContentGuard is a narrow interface for armor guard decision-making.
// Implemented by armor.Guard; used for testability.
type ContentGuard interface {
	DecideContent(ctx context.Context, candidate ingestion.ContentCandidate) (ingestion.Decision, error)
}

// Config configures an Adapter.
type Config struct {
	BotToken          string
	BaseURL           string
	HTTPClient        *http.Client
	TrustedSigningKey ed25519.PublicKey
	TrustedX25519Pub  [32]byte
	OrchestratorPriv  [32]byte
	ContentGuard      ContentGuard
	ReplayCache       *envelope.ReplayCache
	AuditSink         audit.Sink
	Logger            *slog.Logger
	// MaxBodyBytes is the maximum size in bytes for the getUpdates response body.
	// Default: 4 MB if not set.
	MaxBodyBytes int64
	// MaxMessageBytes is the maximum size in bytes for a single message's Text field.
	// Default: 64 KB if not set.
	MaxMessageBytes int64
	// GuardTimeout is the timeout for armor guard DecideContent calls.
	// Default: 5 seconds if not set.
	GuardTimeout time.Duration
	// Ctx is the shutdown-observing context (task 157, task 190).
	Ctx context.Context
	// PollBackoff is the ctx-aware wait between internal re-poll attempts. Default: 1s.
	PollBackoff time.Duration
	// AuthMode selects the inbound auth mode (ADR 063). Zero value defaults to ModeEnvelope.
	AuthMode authz.Mode
	// AuthStore is the persisted approved-sender store for allowlist/pairing modes.
	AuthStore *authz.Store
	// OwnerID is the normalized numeric owner sender ID for pairing mode.
	OwnerID int64
	// OwnerChatID is the raw Telegram chat ID for pairing owner notifications.
	OwnerChatID string
	// Notifier sends plaintext pairing messages (pending reply + owner notification).
	Notifier PairingNotifier
	// GoalCache is the optional shared (chatID, msgID) -> goalID cache populated by both
	// inbound goal messages and outbound Reporter sendMessage responses. When nil,
	// NewAdapter constructs an internal bounded GoalCache.
	GoalCache *GoalCache
	// GoalCacheMaxEntries overrides the capacity of the internal GoalCache when GoalCache
	// is nil. Defaults to DefaultMaxGoalCacheEntries (4096).
	GoalCacheMaxEntries int
}

// PairingNotifier sends a PLAINTEXT message to a Telegram chat for pairing notifications.
type PairingNotifier interface {
	Notify(ctx context.Context, chatID, text string) error
}

// NewAdapter constructs a Telegram channel adapter.
func NewAdapter(config Config) *Adapter {
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{Timeout: DefaultHTTPClientTimeout}
	}
	if config.ReplayCache == nil {
		config.ReplayCache = envelope.NewReplayCache(60 * time.Second)
	}
	if config.Logger == nil {
		config.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if config.MaxBodyBytes <= 0 {
		config.MaxBodyBytes = 4 * 1024 * 1024 // 4 MB default
	}
	if config.MaxMessageBytes <= 0 {
		config.MaxMessageBytes = 64 * 1024 // 64 KB default
	}
	if config.GuardTimeout <= 0 {
		config.GuardTimeout = 5 * time.Second // 5 seconds default
	}
	if config.AuthMode == "" {
		config.AuthMode = authz.ModeEnvelope
	}
	if config.Ctx == nil {
		config.Ctx = context.Background()
	}
	if config.PollBackoff <= 0 {
		config.PollBackoff = time.Second
	}
	goalCache := config.GoalCache
	if goalCache == nil {
		goalCache = NewGoalCache(config.GoalCacheMaxEntries)
	}
	return &Adapter{
		botToken:           config.BotToken,
		baseURL:            config.BaseURL,
		httpClient:         config.HTTPClient,
		trustedSigningKey:  config.TrustedSigningKey,
		trustedX25519Pub:   config.TrustedX25519Pub,
		orchestratorPriv:   config.OrchestratorPriv,
		contentGuard:       config.ContentGuard,
		replayCache:        config.ReplayCache,
		auditSink:          config.AuditSink,
		logger:             config.Logger,
		maxBodyBytes:       config.MaxBodyBytes,
		maxMessageBytes:    config.MaxMessageBytes,
		guardTimeout:       config.GuardTimeout,
		ctx:                config.Ctx,
		preCancelledAtInit: config.Ctx.Err() != nil,
		pollBackoff:        config.PollBackoff,
		authMode:           config.AuthMode,
		authStore:          config.AuthStore,
		ownerID:            config.OwnerID,
		ownerChatID:        config.OwnerChatID,
		notifier:           config.Notifier,
		goalCache:          goalCache,
	}
}

// HTTPClientTimeout returns the configured HTTP client timeout on the adapter.
func (a *Adapter) HTTPClientTimeout() time.Duration {
	if a == nil || a.httpClient == nil {
		return 0
	}
	return a.httpClient.Timeout
}

// GoalCache returns the adapter's bounded (chatID, msgID) -> goalID cache.
func (a *Adapter) GoalCache() *GoalCache {
	if a == nil {
		return nil
	}
	return a.goalCache
}

// Next implements supervisor.MessageSource.Next.
func (a *Adapter) Next() (supervisor.Message, bool, error) {
	for {
		updates, err := a.getUpdates()
		if err != nil {
			err = sanitizeBotToken(err, a.botToken)
			if !a.preCancelledAtInit && a.ctx.Err() != nil {
				a.logger.Debug("adapter shutdown cancelled in-flight getUpdates, terminating Next")
				return supervisor.Message{}, false, nil
			}
			a.logger.Error("getUpdates failed; retrying after backoff", "error", err, "backoff", a.pollBackoff)
			if !a.waitOrShutdown(a.pollBackoff) {
				a.logger.Debug("adapter shutdown during transport-error backoff, terminating Next")
				return supervisor.Message{}, false, nil
			}
			continue
		}

		a.logger.Debug("received updates", "count", len(updates))

		if msg, ok := a.processBatch(updates); ok {
			return msg, true, nil
		}

		a.logger.Debug("no deliverable message from batch; re-polling")
		if !a.waitOrShutdown(a.pollBackoff) {
			a.logger.Debug("adapter shutdown during re-poll backoff, terminating Next")
			return supervisor.Message{}, false, nil
		}
	}
}

// waitOrShutdown blocks for d, returning true if the wait completed normally and false
// if the adapter's shutdown context fired first.
func (a *Adapter) waitOrShutdown(d time.Duration) bool {
	if d <= 0 {
		select {
		case <-a.ctx.Done():
			return false
		default:
			return true
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-a.ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// processBatch scans one getUpdates batch through the authz/envelope -> armor pipeline,
// advancing offset on every update and emitting per-rejection audit events.
func (a *Adapter) processBatch(updates []Update) (supervisor.Message, bool) {
	for _, update := range updates {
		// Advance offset before processing (even if this update is rejected).
		a.offset = int64(update.UpdateID) + 1

		if update.Message == nil || update.Message.Text == "" {
			a.logger.Debug("skipping update: no message or empty text", "update_id", update.UpdateID)
			continue
		}

		a.logger.Debug("processing update", "update_id", update.UpdateID, "text_len", len(update.Message.Text))

		var decision authz.Decision
		if a.authMode == authz.ModePairing {
			decision = authz.DecidePairing(update.Message.senderID(), a.ownerID, update.Message.Text, a.authStore)
		} else {
			decision = authz.Decide(a.authMode, update.Message.senderID(), a.authStore)
		}
		switch decision.Action {
		case authz.ActionRejectDisabled, authz.ActionRejectUnapproved:
			a.logger.Debug("mode rejected update", "update_id", update.UpdateID, "reason", decision.Reason)
			a.emitAuditEvent(string(decision.Reason))
			continue

		case authz.ActionPairingPending:
			a.handlePairingPending(update)
			continue

		case authz.ActionPairingApprove:
			a.handlePairingApprove(update, decision.TargetID)
			continue

		case authz.ActionPairingDeny:
			a.handlePairingDeny(update, decision.TargetID)
			continue

		case authz.ActionPairingMalformed:
			a.handlePairingMalformed(update, decision.Reason)
			continue

		case authz.ActionAcceptPlaintext:
			if int64(len(update.Message.Text)) > a.maxMessageBytes {
				a.logger.Debug("message text exceeds max length (plaintext path)", "update_id", update.UpdateID, "text_len", len(update.Message.Text), "max", a.maxMessageBytes)
				a.emitAuditEvent("text_too_long")
				continue
			}
			msg, ok := a.processPlaintext(update, []byte(update.Message.Text))
			if !ok {
				continue
			}
			a.emitAuditEvent(string(decision.Reason))
			a.logger.Debug("message derived (plaintext path)", "kind", msg.Kind, "goal_id", msg.GoalID)
			return msg, true

		case authz.ActionRouteEnvelope:
			// Fall through to the envelope pipeline below.
		}

		if int64(len(update.Message.Text)) > a.maxMessageBytes {
			a.logger.Debug("message text exceeds max length", "update_id", update.UpdateID, "text_len", len(update.Message.Text), "max", a.maxMessageBytes)
			a.emitAuditEvent("text_too_long")
			continue
		}

		var env envelope.Envelope
		if err := json.Unmarshal([]byte(update.Message.Text), &env); err != nil {
			a.logger.Debug("envelope parse failed", "error", err)
			a.emitAuditEvent("envelope_parse_failed: " + err.Error())
			continue
		}

		plaintext, err := envelope.VerifyAndOpen(
			env,
			a.trustedSigningKey,
			a.replayCache,
			a.orchestratorPriv,
			a.trustedX25519Pub,
		)
		if err != nil {
			a.logger.Debug("envelope verification/decryption failed", "error", err)
			reason := "envelope_rejected"
			if errors.Is(err, envelope.ErrUnknownKey) || errors.Is(err, envelope.ErrBadSignature) {
				reason = "unknown_key"
			} else if errors.Is(err, envelope.ErrReplay) {
				reason = "replay_detected"
			} else if errors.Is(err, envelope.ErrStaleTimestamp) {
				reason = "replay_detected"
			} else if errors.Is(err, envelope.ErrDecryptionFailed) {
				reason = "decryption_failed"
			}
			a.emitAuditEvent(reason)
			continue
		}

		a.logger.Debug("envelope verified and decrypted", "plaintext_len", len(plaintext))

		if env.From != "operator" || env.To != "orchestrator" {
			a.logger.Debug("envelope role mismatch", "from", env.From, "to", env.To)
			a.emitAuditEvent("role_mismatch")
			continue
		}

		msg, ok := a.processPlaintext(update, plaintext)
		if !ok {
			continue
		}
		a.logger.Debug("message derived", "kind", msg.Kind, "goal_id", msg.GoalID)
		return msg, true
	}

	a.logger.Debug("no deliverable message from updates")
	return supervisor.Message{}, false
}

// processPlaintext runs verified/accepted plaintext through armor (as direct user input
// with empty SourceURI so armor invokes `armor check input --json` rather than
// `armor check fetched`) and then derives the typed supervisor.Message.
func (a *Adapter) processPlaintext(update Update, plaintext []byte) (supervisor.Message, bool) {
	candidate, err := ingestion.NewContentCandidate(ingestion.ContentInput{
		ID:        ingestion.CandidateID(fmt.Sprintf("tg-%d", update.UpdateID)),
		Content:   plaintext,
		SourceURI: "",
		MediaType: "text/plain",
		Provenance: ingestion.Provenance{
			TaskID:   fmt.Sprintf("%d", update.UpdateID),
			Executor: "telegram-channel",
		},
	})
	if err != nil {
		a.logger.Debug("content candidate creation failed", "error", err)
		a.emitAuditEvent("candidate_invalid")
		return supervisor.Message{}, false
	}

	ctx, cancel := context.WithTimeout(context.Background(), a.guardTimeout)
	decision, err := a.contentGuard.DecideContent(ctx, candidate)
	cancel()

	if err != nil {
		a.logger.Debug("armor guard error", "error", err)
		a.emitAuditEvent("armor_error")
		return supervisor.Message{}, false
	}

	a.logger.Debug("armor decision", "outcome", decision.Outcome)

	if decision.Outcome != ingestion.DecisionAllow {
		a.logger.Debug("armor rejected", "reason", decision.Reason)
		a.emitAuditEvent("armor_blocked: " + decision.Reason)
		return supervisor.Message{}, false
	}

	msg := a.deriveMessage(update, plaintext)
	return msg, true
}

// deriveMessage maps a verified, armor-passed Telegram update to a typed supervisor.Message
// at the adapter edge (ADR 054 section 2, REQ-190-02):
//   - Replies to any cached message (whether the original inbound goal message or an
//     outbound clarification/plan/sub-goal prompt recorded in GoalCache) resolve
//     replyToGoalID via (chatID, reply_to_message.message_id):
//     * "approve" / "deny" -> MsgApprove / MsgDeny with TaskID="" (plan-level approval)
//     * "approve <taskID>" / "deny <taskID>" -> MsgApprove / MsgDeny with TaskID=<taskID>
//     * "confirm" / "go" / "proceed" (bare) -> MsgConfirm
//     * "cancel" -> MsgCancel
//     * "status" -> MsgStatus
//     * "info <text>" -> MsgInfo with Text=<text>
//     * Any other reply text -> MsgInfo with GoalID=replyToGoalID and Text=trimmed text
//   - When not replying to a cached message (replyToGoalID == ""), "status" / "info" /
//     "cancel" retain their standalone command behavior, while bare "confirm", "approve",
//     "deny", and any other free-form text derive MsgNewGoal with GoalID "tg-<chatID>-<msgID>".
func (a *Adapter) deriveMessage(update Update, plaintext []byte) supervisor.Message {
	text := string(plaintext)
	msgID := strconv.FormatInt(update.Message.MessageID, 10)

	var chatIDInt int64
	chatID := ""
	if update.Message.Chat != nil {
		chatIDInt = update.Message.Chat.ID
		chatID = strconv.FormatInt(chatIDInt, 10)
	}
	a.goalCache.RecordInboundChat(chatID)

	replyToGoalID := ""
	if update.Message.ReplyToMessage != nil {
		if id, ok := a.goalCache.LookupGoal(chatIDInt, update.Message.ReplyToMessage.MessageID); ok {
			replyToGoalID = id
		}
	}

	verb, rest := splitVerb(text)

	switch strings.ToLower(verb) {
	case "status":
		goalID := replyToGoalID
		if goalID == "" && rest != "" {
			goalID = strings.TrimSpace(rest)
		}
		return supervisor.Message{Kind: supervisor.MsgStatus, GoalID: goalID}

	case "info":
		if replyToGoalID != "" {
			a.goalCache.PutMessage(chatIDInt, update.Message.MessageID, replyToGoalID)
		}
		return supervisor.Message{Kind: supervisor.MsgInfo, GoalID: replyToGoalID, Text: rest}

	case "cancel":
		return supervisor.Message{Kind: supervisor.MsgCancel, GoalID: replyToGoalID}

	case "confirm", "go", "proceed":
		if replyToGoalID != "" && strings.TrimSpace(rest) == "" {
			a.goalCache.PutMessage(chatIDInt, update.Message.MessageID, replyToGoalID)
			return supervisor.Message{Kind: supervisor.MsgConfirm, GoalID: replyToGoalID}
		}
		fallthrough

	case "approve", "deny":
		if replyToGoalID != "" && (strings.EqualFold(verb, "approve") || strings.EqualFold(verb, "deny")) {
			kind := supervisor.MsgApprove
			if strings.EqualFold(verb, "deny") {
				kind = supervisor.MsgDeny
			}
			a.goalCache.PutMessage(chatIDInt, update.Message.MessageID, replyToGoalID)
			return supervisor.Message{Kind: kind, GoalID: replyToGoalID, TaskID: strings.TrimSpace(rest)}
		}
		fallthrough

	default:
		if replyToGoalID != "" {
			a.goalCache.PutMessage(chatIDInt, update.Message.MessageID, replyToGoalID)
			return supervisor.Message{
				Kind:   supervisor.MsgInfo,
				GoalID: replyToGoalID,
				Text:   strings.TrimSpace(text),
			}
		}

		goalID := fmt.Sprintf("tg-%s-%s", chatID, msgID)
		a.goalCache.PutMessage(chatIDInt, update.Message.MessageID, goalID)
		a.goalCache.BindGoalChat(goalID, chatID)

		return supervisor.Message{
			Kind:   supervisor.MsgNewGoal,
			GoalID: goalID,
			Goal:   supervisor.Task{ID: goalID, Spec: text},
		}
	}
}

// splitVerb splits a command string into its first word (verb) and the remainder.
func splitVerb(text string) (verb, rest string) {
	for i, r := range text {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			verb = text[:i]
			rest = strings.TrimLeft(text[i+1:], " \t\n\r")
			return verb, rest
		}
	}
	return text, ""
}

// GetUpdatesResponse is the Telegram Bot API response shape for getUpdates.
type GetUpdatesResponse struct {
	OK     bool     `json:"ok"`
	Result []Update `json:"result"`
	Error  string   `json:"error_description,omitempty"`
}

// Update is one Telegram update.
type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message,omitempty"`
}

// Message is a Telegram message.
type Message struct {
	MessageID      int64    `json:"message_id"`
	Text           string   `json:"text"`
	From           *User    `json:"from,omitempty"`
	Chat           *Chat    `json:"chat,omitempty"`
	ReplyToMessage *Message `json:"reply_to_message,omitempty"`
}

// User is the sender of a Telegram message.
type User struct {
	ID int64 `json:"id"`
}

// Chat is a Telegram chat.
type Chat struct {
	ID int64 `json:"id"`
}

func (m *Message) senderID() string {
	if m.From != nil {
		return strconv.FormatInt(m.From.ID, 10)
	}
	if m.Chat != nil {
		return strconv.FormatInt(m.Chat.ID, 10)
	}
	return ""
}

func (m *Message) chatID() string {
	if m.Chat != nil {
		return strconv.FormatInt(m.Chat.ID, 10)
	}
	if m.From != nil {
		return strconv.FormatInt(m.From.ID, 10)
	}
	return ""
}

// getUpdates polls the Telegram Bot API using a context-bound request and scrubs
// botToken from all returned errors (REQ-190-04).
func (a *Adapter) getUpdates() ([]Update, error) {
	params := url.Values{}
	params.Set("offset", strconv.FormatInt(a.offset, 10))
	params.Set("timeout", strconv.Itoa(DefaultPollTimeoutSeconds))

	reqURL := a.baseURL + "/bot" + a.botToken + "/getUpdates?" + params.Encode()

	pollCtx := a.ctx
	if a.preCancelledAtInit || pollCtx == nil {
		pollCtx = context.Background()
	}

	req, err := http.NewRequestWithContext(pollCtx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("telegram: create getUpdates request: %w", sanitizeBotToken(err, a.botToken))
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("telegram: getUpdates request failed: %w", sanitizeBotToken(err, a.botToken))
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	limitedBody := io.LimitReader(resp.Body, a.maxBodyBytes)

	var result GetUpdatesResponse
	if err := json.NewDecoder(limitedBody).Decode(&result); err != nil {
		return nil, fmt.Errorf("telegram: failed to decode getUpdates response: %w", sanitizeBotToken(err, a.botToken))
	}

	if !result.OK {
		return nil, fmt.Errorf("telegram: getUpdates failed: %s", redactBotToken(result.Error, a.botToken))
	}

	return result.Result, nil
}

// emitAuditEvent emits a channel-reject event to the audit sink with the given reason.
func (a *Adapter) emitAuditEvent(reason string) {
	if a.auditSink == nil {
		return
	}

	ev := audit.AuditEvent{
		Action: audit.ActionChannelReject,
		RunID:  "telegram-channel",
		TaskID: "telegram-inbound",
		Detail: audit.EventDetail{
			Reason: reason,
		},
	}

	_ = a.auditSink.Append(ev)
}
