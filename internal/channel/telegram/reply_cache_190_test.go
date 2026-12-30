package telegram_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/channel/telegram"
	"github.com/tkdtaylor/agent-builder/internal/channel/telegram/authz"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TC-190-03: Outbound message_id caching in both PlaintextReporter and ReplyAdapter
// allows replying directly to bot prompts (501 -> confirm, 502 -> approve plan,
// 503 -> approve sub-goal, free-form -> MsgInfo), isolates (chatID, msgID) across
// distinct chats, and enforces bounded cache capacity.
func TestTC190_03_OutboundPromptMessageIDCacheAndReplyThreading(t *testing.T) {
	for _, reporterKind := range []string{"plaintext", "envelope"} {
		reporterKind := reporterKind
		t.Run(reporterKind, func(t *testing.T) {
			var (
				mu      sync.Mutex
				updates []map[string]any
			)
			nextSentID := int64(500)
			nextUpdateID := int64(100)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/sendMessage"):
					mu.Lock()
					nextSentID++
					mid := nextSentID
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]any{
						"ok":     true,
						"result": map[string]any{"message_id": mid},
					})

				case strings.HasSuffix(r.URL.Path, "/getUpdates"):
					mu.Lock()
					var batch []map[string]any
					if len(updates) > 0 {
						batch = append(batch, updates[0])
						updates = updates[1:]
					}
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]any{
						"ok":     true,
						"result": batch,
					})

				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			cache := telegram.NewGoalCache(64)
			cache.BindGoalChat("goal-1", "42")

			var rep supervisor.Reporter
			if reporterKind == "plaintext" {
				rep = telegram.NewPlaintextReporter(telegram.PlaintextReporterConfig{
					BotToken:      "tc190-03-token",
					BaseURL:       srv.URL,
					DefaultChatID: "42",
					HTTPClient:    srv.Client(),
					GoalCache:     cache,
				})
			} else {
				_, orchEdPriv, _, orchXPriv, opXPub, _ := tc117ReplyKeyMaterial(t)
				rep = telegram.NewReplyAdapter(telegram.ReplyConfig{
					BotToken:   "tc190-03-token",
					BaseURL:    srv.URL,
					ChatID:     "42",
					HTTPClient: srv.Client(),
					OrchEdPriv: orchEdPriv,
					OrchXPriv:  orchXPriv,
					OpXPub:     opXPub,
					GoalCache:  cache,
				})
			}

			goalCtx := telegram.WithGoalID(context.Background(), "goal-1")
			// Emit 3 outbound prompts -> assigned message_id 501, 502, 503 in chat 42.
			if err := rep.Report(goalCtx, "Clarification question: which database?"); err != nil {
				t.Fatalf("TC-190-03 (%s): report 501 failed: %v", reporterKind, err)
			}
			if err := rep.Report(goalCtx, "Approve? Plan for goal: build API"); err != nil {
				t.Fatalf("TC-190-03 (%s): report 502 failed: %v", reporterKind, err)
			}
			if err := rep.Report(goalCtx, "Sub-goal goal-1-0 requires approval"); err != nil {
				t.Fatalf("TC-190-03 (%s): report 503 failed: %v", reporterKind, err)
			}

			enqueueReply := func(chatID, msgID, replyToID int64, text string) {
				mu.Lock()
				defer mu.Unlock()
				nextUpdateID++
				updates = append(updates, map[string]any{
					"update_id": nextUpdateID,
					"message": map[string]any{
						"message_id": msgID,
						"text":       text,
						"chat":       map[string]any{"id": chatID},
						"from":       map[string]any{"id": chatID},
						"reply_to_message": map[string]any{
							"message_id": replyToID,
							"chat":       map[string]any{"id": chatID},
						},
					},
				})
			}

			// 1. Reply "confirm" to message_id 501 in chat 42 -> MsgConfirm{GoalID: "goal-1"}
			enqueueReply(42, 601, 501, "confirm")
			// 2. Reply "approve" to message_id 502 in chat 42 -> MsgApprove{GoalID: "goal-1", TaskID: ""}
			enqueueReply(42, 602, 502, "approve")
			// 3. Reply "approve goal-1-0" to message_id 503 in chat 42 -> MsgApprove{GoalID: "goal-1", TaskID: "goal-1-0"}
			enqueueReply(42, 603, 503, "approve goal-1-0")
			// 4. Free-form reply to message_id 501 in chat 42 -> MsgInfo{GoalID: "goal-1", Text: "use PostgreSQL 16"}
			enqueueReply(42, 604, 501, "use PostgreSQL 16")
			// 5. Colliding message_id 501 from DIFFERENT chat_id 99 -> MUST NOT match goal-1!
			enqueueReply(99, 701, 501, "confirm")

			adapter := telegram.NewAdapter(telegram.Config{
				Ctx:          tc157Done(),
				BotToken:     "tc190-03-token",
				BaseURL:      srv.URL,
				HTTPClient:   srv.Client(),
				ContentGuard: &tc117AllowGuard{},
				AuditSink:    audit.NewFakeSink(),
				AuthMode:     authz.ModeOpen,
				GoalCache:    cache,
			})

			m1, ok, err := adapter.Next()
			if err != nil || !ok {
				t.Fatalf("TC-190-03: Next #1 failed: ok=%v err=%v", ok, err)
			}
			if m1.Kind != supervisor.MsgConfirm || m1.GoalID != "goal-1" {
				t.Errorf("TC-190-03: reply to 501 = %+v, want MsgConfirm for goal-1", m1)
			}

			m2, ok, err := adapter.Next()
			if err != nil || !ok {
				t.Fatalf("TC-190-03: Next #2 failed: ok=%v err=%v", ok, err)
			}
			if m2.Kind != supervisor.MsgApprove || m2.GoalID != "goal-1" || m2.TaskID != "" {
				t.Errorf("TC-190-03: reply to 502 = %+v, want plan-level MsgApprove{GoalID:goal-1, TaskID:\"\"}", m2)
			}

			m3, ok, err := adapter.Next()
			if err != nil || !ok {
				t.Fatalf("TC-190-03: Next #3 failed: ok=%v err=%v", ok, err)
			}
			if m3.Kind != supervisor.MsgApprove || m3.GoalID != "goal-1" || m3.TaskID != "goal-1-0" {
				t.Errorf("TC-190-03: reply to 503 = %+v, want sub-goal MsgApprove{GoalID:goal-1, TaskID:goal-1-0}", m3)
			}

			m4, ok, err := adapter.Next()
			if err != nil || !ok {
				t.Fatalf("TC-190-03: Next #4 failed: ok=%v err=%v", ok, err)
			}
			if m4.Kind != supervisor.MsgInfo || m4.GoalID != "goal-1" || m4.Text != "use PostgreSQL 16" {
				t.Errorf("TC-190-03: free-form reply to 501 = %+v, want MsgInfo{GoalID:goal-1, Text:\"use PostgreSQL 16\"}", m4)
			}

			m5, ok, err := adapter.Next()
			if err != nil || !ok {
				t.Fatalf("TC-190-03: Next #5 failed: ok=%v err=%v", ok, err)
			}
			if m5.Kind != supervisor.MsgNewGoal || m5.GoalID == "goal-1" {
				t.Errorf("TC-190-03: colliding message_id 501 from chat 99 matched goal-1 (%+v), want isolated MsgNewGoal", m5)
			}
		})
	}
}

// TC-190-03 boundedness check: GoalCache evicts least-recently-used entries once
// maxEntries is reached so long-running daemons never grow without bound.
func TestTC190_03_GoalCacheBoundedEviction(t *testing.T) {
	cache := telegram.NewGoalCache(3)
	cache.PutMessage(42, 101, "goal-a")
	cache.PutMessage(42, 102, "goal-b")
	cache.PutMessage(42, 103, "goal-c")

	// Touch 101 so 102 becomes least-recently-used.
	if got, ok := cache.LookupGoal(42, 101); !ok || got != "goal-a" {
		t.Fatalf("TC-190-03: LookupGoal(42, 101) = (%q, %v), want (goal-a, true)", got, ok)
	}

	// Insert 104 -> capacity is 3, so 102 must be evicted.
	cache.PutMessage(42, 104, "goal-d")
	if cache.Len() != 3 {
		t.Fatalf("TC-190-03: cache.Len() = %d, want 3", cache.Len())
	}
	if _, ok := cache.LookupGoal(42, 102); ok {
		t.Error("TC-190-03: expected LRU entry (42, 102) to be evicted at capacity 3")
	}
	for _, keep := range []struct {
		msgID int64
		goal  string
	}{
		{101, "goal-a"},
		{103, "goal-c"},
		{104, "goal-d"},
	} {
		if got, ok := cache.LookupGoal(42, keep.msgID); !ok || got != keep.goal {
			t.Errorf("TC-190-03: LookupGoal(42, %d) = (%q, %v), want (%q, true)", keep.msgID, got, ok, keep.goal)
		}
	}
}
