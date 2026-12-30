package telegram

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/envelope"
)

// ReplyAdapter is the Telegram outbound adapter for envelope auth mode. It
// implements supervisor.Reporter by sealing+signing the reply text as an
// internal/envelope.Envelope (ADR 045) and POSTing it via the bot sendMessage
// API. When GoalCache is configured, it also records each returned
// result.message_id against the target chat and goal so operator replies to
// bot prompts thread the right GoalID.
//
// Key roles for outbound replies (orchestrator -> operator):
//   - Ed25519 signer:        orchestrator's Ed25519 private key  (orchEdPriv)
//   - X25519 seal sender:    orchestrator's X25519 private key   (orchXPriv)
//   - X25519 seal recipient: operator's X25519 public key        (opXPub)
//
// This is the exact mirror of the inbound adapter's key roles:
//
//	inbound (operator -> orchestrator): operator signs + seals; orchestrator opens.
//	outbound (orchestrator -> operator): orchestrator signs + seals; operator opens.
type ReplyAdapter struct {
	botToken   string
	baseURL    string
	chatID     string
	httpClient *http.Client
	orchEdPriv ed25519.PrivateKey // orchestrator's Ed25519 private key (signs)
	orchXPriv  [32]byte           // orchestrator's X25519 private key (sender, seals)
	opXPub     [32]byte           // operator's X25519 public key (recipient, sealed to)
	goalCache  *GoalCache
	logger     *slog.Logger
}

// ReplyConfig configures a ReplyAdapter.
type ReplyConfig struct {
	BotToken   string
	BaseURL    string
	ChatID     string
	HTTPClient *http.Client
	// OrchEdPriv is the orchestrator's Ed25519 private key, used to sign replies.
	OrchEdPriv ed25519.PrivateKey
	// OrchXPriv is the orchestrator's X25519 private key, used as the seal sender.
	OrchXPriv [32]byte
	// OpXPub is the operator's X25519 public key, the seal recipient.
	OpXPub [32]byte
	// GoalCache optionally records (chatID, result.message_id) -> goalID for
	// outbound prompts so reply-to commands thread the active GoalID.
	GoalCache *GoalCache
	Logger    *slog.Logger
}

// NewReplyAdapter constructs a ReplyAdapter from config.
func NewReplyAdapter(cfg ReplyConfig) *ReplyAdapter {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &ReplyAdapter{
		botToken:   cfg.BotToken,
		baseURL:    cfg.BaseURL,
		chatID:     strings.TrimSpace(cfg.ChatID),
		httpClient: cfg.HTTPClient,
		orchEdPriv: cfg.OrchEdPriv,
		orchXPriv:  cfg.OrchXPriv,
		opXPub:     cfg.OpXPub,
		goalCache:  cfg.GoalCache,
		logger:     cfg.Logger,
	}
}

// Report implements supervisor.Reporter. It seals the text with X25519/AEAD
// (orchestrator private key as sender, operator public key as recipient), signs
// the sealed envelope with the orchestrator's Ed25519 private key, and POSTs
// the result to the Telegram sendMessage endpoint as the message text.
//
// The plaintext never appears on the wire - only the sealed+signed envelope is
// transmitted. Private key material and bot tokens are never logged.
func (r *ReplyAdapter) Report(ctx context.Context, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	goalID := resolveReportGoalID(ctx, text, r.goalCache)

	// Step 1: Seal the plaintext.
	// Orchestrator is the sender (orchXPriv), operator is the recipient (opXPub).
	ciphertext, nonce, err := envelope.Seal([]byte(text), r.orchXPriv, r.opXPub)
	if err != nil {
		return fmt.Errorf("telegram reply: seal failed: %w", err)
	}

	// Step 2: Build the envelope.
	env := envelope.Envelope{
		From:    "orchestrator",
		To:      "operator",
		Nonce:   hex.EncodeToString(nonce[:]),
		TS:      envelope.NowRFC3339(),
		Payload: hex.EncodeToString(ciphertext),
		Sig:     "",
	}

	// Step 3: Sign the envelope with the orchestrator's Ed25519 private key.
	env, err = envelope.Sign(env, r.orchEdPriv)
	if err != nil {
		return fmt.Errorf("telegram reply: sign failed: %w", err)
	}

	// Step 4: Marshal the envelope to JSON for the wire.
	envJSON, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("telegram reply: marshal envelope: %w", err)
	}

	r.logger.Debug("telegram reply: sending sealed envelope", "nonce_prefix", env.Nonce[:8])

	targetChatID := r.resolveTargetChatID(goalID)
	msgID, err := r.sendMessage(ctx, targetChatID, string(envJSON))
	if err != nil {
		return err
	}
	if r.goalCache != nil && goalID != "" && msgID != 0 {
		if chatIDInt, parseErr := strconv.ParseInt(targetChatID, 10, 64); parseErr == nil {
			r.goalCache.PutMessage(chatIDInt, msgID, goalID)
		}
	}
	return nil
}

func (r *ReplyAdapter) resolveTargetChatID(goalID string) string {
	if goalID != "" && r.goalCache != nil {
		if chatID, ok := r.goalCache.ChatForGoal(goalID); ok && chatID != "" {
			return chatID
		}
	}
	return r.chatID
}

// sendMessageRequest is the Telegram Bot API sendMessage request body.
type sendMessageRequest struct {
	ChatID string `json:"chat_id"`
	Text   string `json:"text"`
}

type sendMessageResult struct {
	MessageID int64 `json:"message_id"`
}

// sendMessageResponse is the Telegram Bot API sendMessage response (minimal).
type sendMessageResponse struct {
	OK          bool              `json:"ok"`
	Result      sendMessageResult `json:"result,omitempty"`
	Description string            `json:"description,omitempty"`
}

// sendMessage POSTs the text as a Telegram sendMessage API call and returns
// the created Telegram message_id (if present in the response).
// The text parameter MUST already be the sealed+signed envelope JSON - the
// plaintext must never be passed here directly.
func (r *ReplyAdapter) sendMessage(ctx context.Context, chatID, text string) (int64, error) {
	reqBody := sendMessageRequest{
		ChatID: chatID,
		Text:   text,
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return 0, fmt.Errorf("telegram reply: marshal sendMessage body: %w", err)
	}

	// Build URL: <baseURL>/bot<token>/sendMessage
	reqURL := r.baseURL + "/bot" + r.botToken + "/sendMessage"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("telegram reply: create request: %w", sanitizeBotToken(err, r.botToken))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("telegram reply: sendMessage request failed: %w", sanitizeBotToken(err, r.botToken))
	}
	defer func() { _ = resp.Body.Close() }()

	var result sendMessageResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&result); err != nil {
		return 0, fmt.Errorf("telegram reply: decode sendMessage response: %w", sanitizeBotToken(err, r.botToken))
	}

	if !result.OK {
		return 0, fmt.Errorf("telegram reply: sendMessage failed: %s", redactBotToken(result.Description, r.botToken))
	}

	r.logger.Debug("telegram reply: sendMessage succeeded")
	return result.Result.MessageID, nil
}
