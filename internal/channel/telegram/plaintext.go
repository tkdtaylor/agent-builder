package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxTelegramMessageRunes is the Telegram Bot API 4096-character limit per
// sendMessage call.
const MaxTelegramMessageRunes = 4096

// ChunkPlaintext splits text into valid UTF-8 chunks of at most maxRunes Unicode
// code points without ever splitting a multi-byte UTF-8 rune, while preserving
// exact concatenation (strings.Join(chunks, "") == text for all valid UTF-8 inputs).
// When maxRunes <= 0, MaxTelegramMessageRunes (4096) is used.
func ChunkPlaintext(text string, maxRunes int) []string {
	if maxRunes <= 0 {
		maxRunes = MaxTelegramMessageRunes
	}
	clean := strings.ToValidUTF8(text, "\uFFFD")
	if clean == "" {
		return []string{""}
	}

	// Prefer breaking right after a newline within the trailing 256 runes of a full
	// chunk so multi-line outputs break on line boundaries without changing total
	// chunk counts on 6000-rune blobs and without dropping the newline character.
	newlineWindowStart := maxRunes - 256
	if newlineWindowStart < 1 {
		newlineWindowStart = 1
	}

	var chunks []string
	for len(clean) > 0 {
		pos := 0
		runesSeen := 0
		lastNewlineSplit := 0

		for pos < len(clean) && runesSeen < maxRunes {
			r, width := utf8.DecodeRuneInString(clean[pos:])
			pos += width
			runesSeen++
			if r == '\n' && runesSeen >= newlineWindowStart && pos < len(clean) {
				lastNewlineSplit = pos
			}
		}

		if pos >= len(clean) {
			chunks = append(chunks, clean)
			break
		}
		splitAt := pos
		if lastNewlineSplit > 0 {
			splitAt = lastNewlineSplit
		}
		chunks = append(chunks, clean[:splitAt])
		clean = clean[splitAt:]
	}
	return chunks
}

// PlaintextReporterConfig configures a PlaintextReporter for keyless Telegram
// auth modes (allowlist, pairing, open).
type PlaintextReporterConfig struct {
	BotToken      string
	BaseURL       string
	DefaultChatID string
	HTTPClient    *http.Client
	GoalCache     *GoalCache
	MaxChunkRunes int
	Logger        *slog.Logger
}

// PlaintextReporter implements supervisor.Reporter for keyless Telegram auth
// modes (allowlist, pairing, open) by routing plaintext reports to the goal's
// originating chat_id (falling back to DefaultChatID or last inbound chat_id),
// splitting messages > 4096 runes into valid UTF-8 chunks, and recording every
// returned result.message_id against the goal in GoalCache.
type PlaintextReporter struct {
	botToken      string
	baseURL       string
	defaultChatID string
	httpClient    *http.Client
	goalCache     *GoalCache
	maxChunkRunes int
	logger        *slog.Logger
}

// NewPlaintextReporter constructs a PlaintextReporter from cfg.
func NewPlaintextReporter(cfg PlaintextReporterConfig) *PlaintextReporter {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	maxRunes := cfg.MaxChunkRunes
	if maxRunes <= 0 {
		maxRunes = MaxTelegramMessageRunes
	}
	return &PlaintextReporter{
		botToken:      cfg.BotToken,
		baseURL:       cfg.BaseURL,
		defaultChatID: strings.TrimSpace(cfg.DefaultChatID),
		httpClient:    cfg.HTTPClient,
		goalCache:     cfg.GoalCache,
		maxChunkRunes: maxRunes,
		logger:        cfg.Logger,
	}
}

// Report implements supervisor.Reporter.
func (r *PlaintextReporter) Report(ctx context.Context, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	goalID := resolveReportGoalID(ctx, text, r.goalCache)
	chatID := r.resolveTargetChatID(goalID)
	if chatID == "" {
		return errors.New("telegram plaintext reply: no target chat_id available for outbound report")
	}

	chunks := ChunkPlaintext(text, r.maxChunkRunes)
	for _, chunk := range chunks {
		msgID, err := r.sendChunk(ctx, chatID, chunk)
		if err != nil {
			return err
		}
		if r.goalCache != nil && goalID != "" && msgID != 0 {
			if chatIDInt, parseErr := strconv.ParseInt(chatID, 10, 64); parseErr == nil {
				r.goalCache.PutMessage(chatIDInt, msgID, goalID)
			}
		}
	}
	return nil
}

func (r *PlaintextReporter) resolveTargetChatID(goalID string) string {
	if goalID != "" && r.goalCache != nil {
		if chatID, ok := r.goalCache.ChatForGoal(goalID); ok && chatID != "" {
			return chatID
		}
	}
	if r.defaultChatID != "" {
		return r.defaultChatID
	}
	if r.goalCache != nil {
		return r.goalCache.LastChatID()
	}
	return ""
}

func (r *PlaintextReporter) sendChunk(ctx context.Context, chatID, chunk string) (int64, error) {
	reqBody := sendMessageRequest{
		ChatID: chatID,
		Text:   chunk,
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return 0, fmt.Errorf("telegram plaintext reply: marshal sendMessage body: %w", err)
	}

	reqURL := r.baseURL + "/bot" + r.botToken + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("telegram plaintext reply: create request: %w", sanitizeBotToken(err, r.botToken))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("telegram plaintext reply: sendMessage request failed: %w", sanitizeBotToken(err, r.botToken))
	}
	defer func() { _ = resp.Body.Close() }()

	var result sendMessageResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&result); err != nil {
		return 0, fmt.Errorf("telegram plaintext reply: decode sendMessage response: %w", sanitizeBotToken(err, r.botToken))
	}
	if !result.OK {
		return 0, fmt.Errorf("telegram plaintext reply: sendMessage failed: %s", redactBotToken(result.Description, r.botToken))
	}

	r.logger.Debug("telegram plaintext reply: sendMessage succeeded", "chat_id", chatID)
	return result.Result.MessageID, nil
}
