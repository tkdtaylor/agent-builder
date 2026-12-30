package telegram_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/channel/telegram"
	"github.com/tkdtaylor/agent-builder/internal/channel/telegram/authz"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TC-190-04: Pairing command disambiguation (`pair approve <id>` / `pair deny <id>`)
// vs sub-goal/plan approval (`approve 183` / `approve`) and 0600 fsync persistence.
func TestTC190_04_PairingCommandDisambiguationAndDurablePersistence(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "approved.json")

	store := authz.NewStore(storePath)
	if err := store.Load(); err != nil {
		t.Fatalf("TC-190-04: store.Load: %v", err)
	}
	if err := store.Add("1000"); err != nil {
		t.Fatalf("TC-190-04: seed owner 1000: %v", err)
	}
	if err := store.Persist(); err != nil {
		t.Fatalf("TC-190-04: seed Persist: %v", err)
	}

	var (
		mu      sync.Mutex
		updates []map[string]any
	)
	enqueue := func(updateID, msgID, senderID, replyToID int64, text string) {
		mu.Lock()
		defer mu.Unlock()
		msg := map[string]any{
			"message_id": msgID,
			"text":       text,
			"from":       map[string]any{"id": senderID},
			"chat":       map[string]any{"id": senderID},
		}
		if replyToID > 0 {
			msg["reply_to_message"] = map[string]any{
				"message_id": replyToID,
				"chat":       map[string]any{"id": senderID},
			}
		}
		updates = append(updates, map[string]any{
			"update_id": updateID,
			"message":   msg,
		})
	}

	// Step 1: Unknown stranger 2222 sends "hello".
	enqueue(1, 10, 2222, 0, "hello")
	// Step 2: Owner 1000 replies "approve 183" to cached goal prompt 888 in chat 1000.
	enqueue(2, 11, 1000, 888, "approve 183")
	// Step 3: Owner 1000 sends "pair approve 2222" -> consumed by pairing; 2222 approved.
	enqueue(3, 12, 1000, 0, "pair approve 2222")
	// Step 4: Newly-approved sender 2222 sends "status" -> accepted normally!
	enqueue(4, 13, 2222, 0, "status")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		var batch []map[string]any
		if len(updates) > 0 {
			batch = append(batch, updates[0])
			updates = updates[1:]
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": batch})
	}))
	defer srv.Close()

	cache := telegram.NewGoalCache(64)
	// Seed cached goal prompt (chatID=1000, msgID=888) -> "goal-alpha".
	cache.PutMessage(1000, 888, "goal-alpha")

	notifier := telegram.NewFakeNotifier()
	sink := audit.NewFakeSink()
	adapter := telegram.NewAdapter(telegram.Config{
		Ctx:          tc157Done(),
		BotToken:     "tc190-04-token",
		BaseURL:      srv.URL,
		HTTPClient:   srv.Client(),
		ContentGuard: &mode151Guard{},
		AuditSink:    sink,
		AuthMode:     authz.ModePairing,
		AuthStore:    store,
		OwnerID:      1000,
		OwnerChatID:  "1000",
		Notifier:     notifier,
		GoalCache:    cache,
	})

	// 1. Stranger 2222 -> pending, no deliverable supervisor.Message, owner notified
	//    with "pair approve 2222" / "pair deny 2222".
	if _, ok, err := adapter.Next(); err != nil || ok {
		t.Fatalf("TC-190-04: stranger Next() = (ok=%v, err=%v), want (false, nil)", ok, err)
	}
	ownerMsgs := notifTo(notifier, "1000")
	if len(ownerMsgs) != 1 {
		t.Fatalf("TC-190-04: owner notifications = %d, want 1", len(ownerMsgs))
	}
	if !strings.Contains(ownerMsgs[0], "pair approve 2222") || !strings.Contains(ownerMsgs[0], "pair deny 2222") {
		t.Fatalf("TC-190-04: owner notification %q missing 'pair approve 2222' / 'pair deny 2222'", ownerMsgs[0])
	}

	// 2. Owner 1000 replies "approve 183" to cached prompt 888 -> MUST route as
	//    MsgApprove{GoalID: "goal-alpha", TaskID: "183"} and MUST NOT add "183" to store!
	approveMsg, ok, err := adapter.Next()
	if err != nil || !ok {
		t.Fatalf("TC-190-04: owner 'approve 183' Next() = (ok=%v, err=%v), want deliverable MsgApprove", ok, err)
	}
	if approveMsg.Kind != supervisor.MsgApprove || approveMsg.GoalID != "goal-alpha" || approveMsg.TaskID != "183" {
		t.Fatalf("TC-190-04: owner 'approve 183' derived %+v, want MsgApprove{GoalID:goal-alpha, TaskID:183}", approveMsg)
	}
	if contains183, cerr := store.Contains("183"); cerr != nil || contains183 {
		t.Fatalf("TC-190-04: store.Contains(\"183\") = (%v, %v), want (false, nil) - sub-goal ID must never pollute sender store", contains183, cerr)
	}

	// 3. Owner 1000 sends "pair approve 2222" -> consumed by pairing (ok=false on this
	//    single-poll step, or immediately followed by update 4 in Next's internal loop!
	//    Note: Next() loops until a deliverable message OR waitOrShutdown on tc157Done(),
	//    so Next() consumes update 3 ("pair approve 2222") and returns false after 1 poll).
	if _, ok, err := adapter.Next(); err != nil || ok {
		t.Fatalf("TC-190-04: owner 'pair approve 2222' Next() = (ok=%v, err=%v), want (false, nil)", ok, err)
	}
	if contains2222, cerr := store.Contains("2222"); cerr != nil || !contains2222 {
		t.Fatalf("TC-190-04: store.Contains(\"2222\") = (%v, %v), want (true, nil)", contains2222, cerr)
	}

	// Verify durable 0600 file permissions and fresh-instance reload.
	fi, err := os.Stat(storePath)
	if err != nil {
		t.Fatalf("TC-190-04: os.Stat(%q): %v", storePath, err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("TC-190-04: store file permissions = %04o, want 0600", perm)
	}
	reloaded := authz.NewStore(storePath)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("TC-190-04: reloaded.Load: %v", err)
	}
	if ok2222, _ := reloaded.Contains("2222"); !ok2222 {
		t.Error("TC-190-04: fresh reloaded store missing approved sender 2222")
	}
	if ok183, _ := reloaded.Contains("183"); ok183 {
		t.Error("TC-190-04: fresh reloaded store unexpectedly contains task ID 183")
	}

	// 4. Sender 2222 now routes "status" normally as MsgStatus.
	statusMsg, ok, err := adapter.Next()
	if err != nil || !ok || statusMsg.Kind != supervisor.MsgStatus {
		t.Fatalf("TC-190-04: approved sender 2222 Next() = (%+v, ok=%v, err=%v), want MsgStatus", statusMsg, ok, err)
	}
}
