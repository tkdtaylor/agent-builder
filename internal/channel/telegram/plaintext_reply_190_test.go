package telegram_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/tkdtaylor/agent-builder/internal/channel/telegram"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

var _ supervisor.Reporter = (*telegram.PlaintextReporter)(nil)

// TC-190-02: ChunkPlaintext never splits multi-byte UTF-8 runes across the 4096-rune
// boundary and concatenates back losslessly, and PlaintextReporter routes reports to
// each goal's originating chat_id (with DefaultChatID fallback for fleet broadcasts).
func TestTC190_02_PlaintextReporterChunkingAndChatRouting(t *testing.T) {
	// Build a string of 8500 multi-byte runes (3-byte CJK + 4-byte emoji) so byte
	// length (~29,000 bytes) far exceeds 4096 while rune count is 8500 -> 3 chunks.
	var sb strings.Builder
	for i := 0; i < 8500; i++ {
		if i%2 == 0 {
			sb.WriteRune('漢')
		} else {
			sb.WriteRune('🛰')
		}
	}
	original := sb.String()

	chunks := telegram.ChunkPlaintext(original, telegram.MaxTelegramMessageRunes)
	if len(chunks) != 3 {
		t.Fatalf("TC-190-02: len(chunks) = %d, want 3 for 8500 runes", len(chunks))
	}
	for i, c := range chunks {
		if !utf8.ValidString(c) {
			t.Fatalf("TC-190-02: chunk %d contains invalid UTF-8", i)
		}
		if rc := utf8.RuneCountInString(c); rc > telegram.MaxTelegramMessageRunes {
			t.Fatalf("TC-190-02: chunk %d rune count = %d, exceeds %d", i, rc, telegram.MaxTelegramMessageRunes)
		}
	}
	if strings.Join(chunks, "") != original {
		t.Fatal("TC-190-02: joined chunks did not match original multi-byte UTF-8 text")
	}

	type posted struct {
		ChatID string `json:"chat_id"`
		Text   string `json:"text"`
	}
	var (
		mu    sync.Mutex
		posts []posted
	)
	seqID := int64(700)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p posted
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		seqID++
		id := seqID
		posts = append(posts, p)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"result": map[string]any{"message_id": id},
		})
	}))
	defer srv.Close()

	cache := telegram.NewGoalCache(64)
	cache.BindGoalChat("tg-998877-1", "998877")
	cache.BindGoalChat("tg-112233-2", "112233")

	rep := telegram.NewPlaintextReporter(telegram.PlaintextReporterConfig{
		BotToken:      "test-plaintext-token",
		BaseURL:       srv.URL,
		DefaultChatID: "555000",
		HTTPClient:    srv.Client(),
		GoalCache:     cache,
	})

	if err := rep.Report(telegram.WithGoalID(context.Background(), "tg-998877-1"), original); err != nil {
		t.Fatalf("TC-190-02: Report for tg-998877-1 failed: %v", err)
	}
	if err := rep.Report(telegram.WithGoalID(context.Background(), "tg-112233-2"), "short reply"); err != nil {
		t.Fatalf("TC-190-02: Report for tg-112233-2 failed: %v", err)
	}
	// Fleet broadcast with no GoalID falls back to DefaultChatID.
	if err := rep.Report(context.Background(), "fleet status: 2 goals"); err != nil {
		t.Fatalf("TC-190-02: fleet Report failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(posts) != 5 {
		t.Fatalf("TC-190-02: total POSTs = %d, want 5 (3 chunks + 1 goal2 + 1 fleet)", len(posts))
	}
	for i := 0; i < 3; i++ {
		if posts[i].ChatID != "998877" {
			t.Errorf("TC-190-02: post[%d].ChatID = %q, want 998877", i, posts[i].ChatID)
		}
	}
	if posts[3].ChatID != "112233" || posts[3].Text != "short reply" {
		t.Errorf("TC-190-02: post[3] = %+v, want chat 112233 / 'short reply'", posts[3])
	}
	if posts[4].ChatID != "555000" {
		t.Errorf("TC-190-02: fleet post[4].ChatID = %q, want fallback DefaultChatID 555000", posts[4].ChatID)
	}
}
