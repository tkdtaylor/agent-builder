package cli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/channel/telegram"
	"github.com/tkdtaylor/agent-builder/internal/envelope"
	"github.com/tkdtaylor/agent-builder/internal/loop"
	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/policy"
	runtimewiring "github.com/tkdtaylor/agent-builder/internal/runtime"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
	"github.com/tkdtaylor/agent-builder/internal/tasksource"
)

type tc190FullKeys struct {
	opEdPub     ed25519.PublicKey
	opEdPriv    ed25519.PrivateKey
	opXPub      [32]byte
	opXPriv     [32]byte
	orchXPub    [32]byte
	orchXPriv   [32]byte
	orchEdPub   ed25519.PublicKey
	orchEdPriv  ed25519.PrivateKey
	opReplyPub  [32]byte
	opReplyPriv [32]byte
}

func tc190GenFullKeys(t *testing.T) tc190FullKeys {
	t.Helper()
	opEdPub, opEdPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("opEd keygen: %v", err)
	}
	opXPub, opXPriv, err := envelope.GenerateKeyPair()
	if err != nil {
		t.Fatalf("opX keygen: %v", err)
	}
	orchXPub, orchXPriv, err := envelope.GenerateKeyPair()
	if err != nil {
		t.Fatalf("orchX keygen: %v", err)
	}
	orchEdPub, orchEdPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("orchEd keygen: %v", err)
	}
	opReplyPub, opReplyPriv, err := envelope.GenerateKeyPair()
	if err != nil {
		t.Fatalf("opReply keygen: %v", err)
	}
	return tc190FullKeys{
		opEdPub:     opEdPub,
		opEdPriv:    opEdPriv,
		opXPub:      opXPub,
		opXPriv:     opXPriv,
		orchXPub:    orchXPub,
		orchXPriv:   orchXPriv,
		orchEdPub:   orchEdPub,
		orchEdPriv:  orchEdPriv,
		opReplyPub:  opReplyPub,
		opReplyPriv: opReplyPriv,
	}
}

type tc190SentMessage struct {
	ChatID    string
	WireText  string
	MessageID int64
}

type tc190BotServer struct {
	srv    *httptest.Server
	postCh chan tc190SentMessage

	mu           sync.Mutex
	updates      []map[string]any
	nextUpdateID int64
	nextMsgID    int64
	sent         []tc190SentMessage
}

func newTC190BotServer(t *testing.T) *tc190BotServer {
	t.Helper()
	b := &tc190BotServer{
		postCh:       make(chan tc190SentMessage, 64),
		nextUpdateID: 1000,
		nextMsgID:    500,
	}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			offsetStr := r.URL.Query().Get("offset")
			var offset int64
			if offsetStr != "" {
				offset, _ = strconv.ParseInt(offsetStr, 10, 64)
			}
			b.mu.Lock()
			var batch []map[string]any
			kept := b.updates[:0]
			for _, u := range b.updates {
				uid := u["update_id"].(int64)
				if uid >= offset {
					batch = append(batch, u)
				} else {
					kept = append(kept, u)
				}
			}
			b.updates = kept
			b.mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"result": batch,
			})

		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var body struct {
				ChatID string `json:"chat_id"`
				Text   string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			b.mu.Lock()
			b.nextMsgID++
			msgID := b.nextMsgID
			rec := tc190SentMessage{
				ChatID:    body.ChatID,
				WireText:  body.Text,
				MessageID: msgID,
			}
			b.sent = append(b.sent, rec)
			b.mu.Unlock()

			b.postCh <- rec

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": map[string]any{
					"message_id": msgID,
				},
			})

		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *tc190BotServer) enqueuePlaintext(msgID, chatID int64, replyToMsgID int64, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextUpdateID++
	msg := map[string]any{
		"message_id": msgID,
		"text":       text,
		"chat":       map[string]any{"id": chatID},
		"from":       map[string]any{"id": chatID},
	}
	if replyToMsgID > 0 {
		msg["reply_to_message"] = map[string]any{
			"message_id": replyToMsgID,
			"chat":       map[string]any{"id": chatID},
		}
	}
	b.updates = append(b.updates, map[string]any{
		"update_id": b.nextUpdateID,
		"message":   msg,
	})
}

func (b *tc190BotServer) enqueueSealed(t *testing.T, k tc190FullKeys, msgID, chatID int64, replyToMsgID int64, plaintext string) {
	t.Helper()
	ciphertext, nonce, err := envelope.Seal([]byte(plaintext), k.opXPriv, k.orchXPub)
	if err != nil {
		t.Fatalf("seal inbound: %v", err)
	}
	env := envelope.Envelope{
		From:    "operator",
		To:      "orchestrator",
		Nonce:   hex.EncodeToString(nonce[:]),
		TS:      envelope.NowRFC3339(),
		Payload: hex.EncodeToString(ciphertext),
	}
	env, err = envelope.Sign(env, k.opEdPriv)
	if err != nil {
		t.Fatalf("sign inbound: %v", err)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal inbound: %v", err)
	}
	b.enqueuePlaintext(msgID, chatID, replyToMsgID, string(raw))
}

func (b *tc190BotServer) awaitPost(t *testing.T, label string) tc190SentMessage {
	t.Helper()
	select {
	case msg := <-b.postCh:
		return msg
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Telegram /sendMessage POST (%s)", label)
		return tc190SentMessage{}
	}
}

func tc190DecodeOutbound(t *testing.T, mode string, wire string, k tc190FullKeys, replay *envelope.ReplayCache) string {
	t.Helper()
	if mode == "envelope" {
		var env envelope.Envelope
		if err := json.Unmarshal([]byte(wire), &env); err != nil {
			t.Fatalf("envelope mode /sendMessage text is not valid envelope JSON: %v (wire=%q)", err, wire)
		}
		pt, err := envelope.VerifyAndOpen(env, k.orchEdPub, replay, k.opReplyPriv, k.orchXPub)
		if err != nil {
			t.Fatalf("envelope mode VerifyAndOpen failed: %v", err)
		}
		return string(pt)
	}
	if strings.HasPrefix(strings.TrimSpace(wire), `{"from":"orchestrator"`) {
		t.Fatalf("plaintext mode /sendMessage leaked envelope JSON on wire: %q", wire)
	}
	return wire
}

// TC-190-01: End-to-end Telegram outbound reporter wiring across intake,
// clarification, confirmation, plan approval, worker dispatch, status, and
// escalation in BOTH envelope and allowlist modes with ov.reporter == nil.
func TestTC190_01_TelegramOutboundReporterWiredEndToEnd(t *testing.T) {
	for _, mode := range []string{"envelope", "allowlist"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			setBaseConfigEnv(t)

			origRunWorker := runWorker
			t.Cleanup(func() { runWorker = origRunWorker })
			runWorker = func(_ context.Context, _ runtimewiring.Config, _ io.Writer) error {
				return nil
			}

			bot := newTC190BotServer(t)
			keys := tc190GenFullKeys(t)
			outboundReplay := envelope.NewReplayCache(60 * time.Second)
			armorFixture := tc158ArmorFixture(t)
			storeDir := t.TempDir()

			envMap := map[string]string{
				EnvInbound:             "telegram",
				EnvTelegramAuthMode:    mode,
				EnvTelegramBotToken:    "190001:TEST_TOKEN_190_01",
				EnvTelegramBaseURL:     bot.srv.URL,
				EnvTelegramPollBackoff: "2ms",
				EnvTelegramArmorBin:    armorFixture,
				// Interactive intake + mandatory plan approval so every outbound prompt
				// stage is exercised over the live control loop.
				"AGENT_BUILDER_INTAKE": "clarify",
				EnvRequireApproval:     "true",
			}
			if mode == "envelope" {
				envMap[EnvTelegramChatID] = "42"
				envMap[EnvTelegramSigningKey] = hex.EncodeToString(keys.opEdPub)
				envMap[EnvTelegramX25519Pub] = hex.EncodeToString(keys.opXPub[:])
				envMap[EnvTelegramOrchPriv] = hex.EncodeToString(keys.orchXPriv[:])
				envMap[EnvTelegramOrchEdPriv] = hex.EncodeToString(keys.orchEdPriv)
				envMap[EnvTelegramOpX25519Pub] = hex.EncodeToString(keys.opReplyPub[:])
			} else {
				envMap[EnvTelegramApprovedStore] = filepath.Join(storeDir, "approved.json")
				envMap[EnvTelegramApprovedIDs] = "42"
			}

			var stdoutBuf, stderrBuf bytes.Buffer
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var capturedStatusWriter loop.StatusWriter
			reg := orchestrator.NewStatusRegistry()

			oc, cleanup, err := assembleOrchestrate(
				Config{Stdout: &stdoutBuf, Stderr: &stderrBuf},
				assembleOverrides{
					ctx:            ctx,
					getenv:         func(k string) string { return envMap[k] },
					policyClient:   &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
					auditSink:      audit.NewFakeSink(),
					planner:        orchestrator.NewStructuredPlanner("coding-agent"),
					signingKey:     testSigningKey(t),
					registry:       reg,
					onStatusWriter: func(sw loop.StatusWriter) { capturedStatusWriter = sw },
					// ov.reporter and ov.dispatch intentionally left nil so assembleOrchestrate
					// wires the real Telegram Reporter into orchestrator.New, newTransportDispatch,
					// reporterStatusWriter, and statusHandler (REQ-190-01).
				},
			)
			if err != nil {
				t.Fatalf("TC-190-01 (%s): assembleOrchestrate failed: %v", mode, err)
			}
			defer cleanup()

			if mode == "envelope" {
				if _, ok := oc.reporter.(*telegram.ReplyAdapter); !ok {
					t.Fatalf("TC-190-01 (envelope): oc.reporter = %T, want *telegram.ReplyAdapter", oc.reporter)
				}
			} else {
				if _, ok := oc.reporter.(*telegram.PlaintextReporter); !ok {
					t.Fatalf("TC-190-01 (allowlist): oc.reporter = %T, want *telegram.PlaintextReporter", oc.reporter)
				}
			}

			loopDone := make(chan error, 1)
			go func() {
				loopDone <- runControlLoop(ctx, oc)
			}()

			sendInbound := func(msgID int64, replyTo int64, text string) {
				if mode == "envelope" {
					bot.enqueueSealed(t, keys, msgID, 42, replyTo, text)
				} else {
					bot.enqueuePlaintext(msgID, 42, replyTo, text)
				}
			}

			// 1. Send ambiguous new goal -> expect clarification question on /sendMessage.
			sendInbound(10, 0, "build widget")
			clarifyPost := bot.awaitPost(t, "clarification question")
			if clarifyPost.ChatID != "42" {
				t.Fatalf("TC-190-01 (%s): clarify chat_id = %q, want 42", mode, clarifyPost.ChatID)
			}
			clarifyText := tc190DecodeOutbound(t, mode, clarifyPost.WireText, keys, outboundReplay)
			if !strings.Contains(strings.ToLower(clarifyText), "repository") {
				t.Fatalf("TC-190-01 (%s): unexpected clarification prompt %q", mode, clarifyText)
			}

			// 2. Reply directly to the bot's clarification prompt message_id (501) with
			//    free-form repository context -> expect ready-to-confirm prompt (502).
			sendInbound(11, clarifyPost.MessageID, "github.com/acme/widget")
			readyPost := bot.awaitPost(t, "ready-to-confirm prompt")
			readyText := tc190DecodeOutbound(t, mode, readyPost.WireText, keys, outboundReplay)
			if !strings.Contains(readyText, "tg-42-10") || !strings.Contains(strings.ToLower(readyText), "confirm") {
				t.Fatalf("TC-190-01 (%s): unexpected ready prompt %q", mode, readyText)
			}

			// 3. Reply "confirm" to the bot's ready prompt message_id -> expect plan approval prompt.
			sendInbound(12, readyPost.MessageID, "confirm")
			approvalPost := bot.awaitPost(t, "plan approval prompt")
			approvalText := tc190DecodeOutbound(t, mode, approvalPost.WireText, keys, outboundReplay)
			if !strings.Contains(approvalText, "Approve?") {
				t.Fatalf("TC-190-01 (%s): unexpected plan approval prompt %q", mode, approvalText)
			}

			// 4. Reply "approve" to the bot's plan approval message_id -> expect worker
			//    sub-goal completion report AND final plan completion summary on /sendMessage.
			sendInbound(13, approvalPost.MessageID, "approve")
			postA := bot.awaitPost(t, "dispatch report #1")
			postB := bot.awaitPost(t, "dispatch report #2")
			textA := tc190DecodeOutbound(t, mode, postA.WireText, keys, outboundReplay)
			textB := tc190DecodeOutbound(t, mode, postB.WireText, keys, outboundReplay)
			combinedCompletion := textA + "\n" + textB
			if !strings.Contains(combinedCompletion, "worker completed sub-goal") {
				t.Errorf("TC-190-01 (%s): missing worker sub-goal report on Telegram: %q", mode, combinedCompletion)
			}
			if !strings.Contains(combinedCompletion, "Goal:") {
				t.Errorf("TC-190-01 (%s): missing final plan result summary on Telegram: %q", mode, combinedCompletion)
			}

			// 5. Reply "status" to the approval prompt -> expect statusHandler output on /sendMessage.
			sendInbound(14, approvalPost.MessageID, "status")
			statusPost := bot.awaitPost(t, "per-goal status report")
			statusText := tc190DecodeOutbound(t, mode, statusPost.WireText, keys, outboundReplay)
			if !strings.Contains(statusText, "status tg-42-10:") {
				t.Errorf("TC-190-01 (%s): unexpected status report %q", mode, statusText)
			}

			// 6. Verify reporterStatusWriter also posts escalations to Telegram, not stdout.
			if capturedStatusWriter == nil {
				t.Fatalf("TC-190-01 (%s): onStatusWriter was not invoked", mode)
			}
			if _, werr := capturedStatusWriter.WriteStatus("tg-42-10", tasksource.WritableStatusNeedsHuman); werr != nil {
				t.Fatalf("TC-190-01 (%s): statusWriter.WriteStatus failed: %v", mode, werr)
			}
			escPost := bot.awaitPost(t, "statusWriter escalation report")
			escText := tc190DecodeOutbound(t, mode, escPost.WireText, keys, outboundReplay)
			if !strings.Contains(escText, "needs-human: goal tg-42-10 escalated") {
				t.Errorf("TC-190-01 (%s): unexpected escalation report %q", mode, escText)
			}

			cancel()
			select {
			case lerr := <-loopDone:
				if lerr != nil {
					t.Fatalf("TC-190-01 (%s): runControlLoop returned error: %v", mode, lerr)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("TC-190-01 (%s): runControlLoop did not exit after cancel", mode)
			}

			// Crucial REQ-190-01 assertion: zero reports leaked solely to config.Stdout.
			if gotStdout := stdoutBuf.String(); gotStdout != "" {
				t.Fatalf("TC-190-01 (%s): expected empty stdout when Telegram reporter is active, got %q", mode, gotStdout)
			}
		})
	}
}

type tc190StaticAnswerAnalyzer struct{}

func (tc190StaticAnswerAnalyzer) Analyze(_ supervisor.Task) (orchestrator.GoalAnalysis, error) {
	return orchestrator.GoalAnalysis{Kind: orchestrator.KindAnswer, CapabilityTier: 1}, nil
}

type tc190StaticAnswerer struct {
	answer string
}

func (a tc190StaticAnswerer) Answer(_ context.Context, _ string, _ int) (string, error) {
	return a.answer, nil
}

// TC-190-02: Keyless plaintext modes (allowlist) assemble without the 5 crypto
// keys or AGENT_BUILDER_TELEGRAM_CHAT_ID, route outbound replies to the goal's
// originating chat_id, split 6000-rune answers into valid <= 4096-rune UTF-8
// chunks, and preserve envelope mode's fail-fast crypto key checks.
func TestTC190_02_KeylessPlaintextModeAndChunking(t *testing.T) {
	setBaseConfigEnv(t)

	bot := newTC190BotServer(t)
	armorFixture := tc158ArmorFixture(t)
	storePath := filepath.Join(t.TempDir(), "approved.json")

	// Leave ALL 5 crypto keys AND AGENT_BUILDER_TELEGRAM_CHAT_ID unset.
	allowlistEnv := map[string]string{
		EnvInbound:               "telegram",
		EnvTelegramAuthMode:      "allowlist",
		EnvTelegramBotToken:      "190002:TEST_TOKEN_190_02",
		EnvTelegramBaseURL:       bot.srv.URL,
		EnvTelegramApprovedStore: storePath,
		EnvTelegramApprovedIDs:   "998877",
		EnvTelegramArmorBin:      armorFixture,
		EnvTelegramPollBackoff:   "2ms",
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	oc, cleanup, err := assembleOrchestrate(
		Config{Stdout: &stdoutBuf, Stderr: &stderrBuf},
		assembleOverrides{
			ctx:          ctx,
			getenv:       func(k string) string { return allowlistEnv[k] },
			policyClient: &perActionPolicy{spawnPlan: policy.DecisionAllow, spawnWorker: map[string]policy.Decision{}},
			dispatch:     (&spyDispatch{}).fn,
			auditSink:    audit.NewFakeSink(),
			planner:      newPerGoalPlanner(),
			signingKey:   testSigningKey(t),
		},
	)
	if err != nil {
		t.Fatalf("TC-190-02: assembleOrchestrate in keyless allowlist mode failed: %v", err)
	}
	defer cleanup()

	if _, ok := oc.reporter.(*telegram.PlaintextReporter); !ok {
		t.Fatalf("TC-190-02: oc.reporter = %T, want *telegram.PlaintextReporter", oc.reporter)
	}

	// Build a 6000-rune general-task answer containing multi-byte UTF-8 runes across
	// the 4096-rune split boundary so any byte-slicing bug would corrupt UTF-8.
	var answerBuilder strings.Builder
	for i := 0; i < 6000; i++ {
		if i%5 == 0 {
			answerBuilder.WriteRune('日') // 3-byte UTF-8 rune
		} else if i%7 == 0 {
			answerBuilder.WriteRune('🚀') // 4-byte UTF-8 rune
		} else {
			answerBuilder.WriteByte('a' + byte(i%26))
		}
	}
	fullAnswer := answerBuilder.String()
	if gotRunes := utf8.RuneCountInString(fullAnswer); gotRunes != 6000 {
		t.Fatalf("TC-190-02: fixture answer rune count = %d, want 6000", gotRunes)
	}

	// Drive inbound goal from chat_id: 998877 through the assembled Telegram Adapter.
	bot.enqueuePlaintext(77, 998877, 0, "explain the deployment architecture")
	msg, ok, err := oc.source.Next()
	if err != nil || !ok {
		t.Fatalf("TC-190-02: oc.source.Next() = (ok=%v, err=%v), want deliverable MsgNewGoal", ok, err)
	}
	if msg.GoalID != "tg-998877-77" {
		t.Fatalf("TC-190-02: msg.GoalID = %q, want tg-998877-77", msg.GoalID)
	}

	// Drive general-task answer completion through an Orchestrator wired to oc.reporter.
	answerOrch := orchestrator.New(
		newPerGoalPlanner(),
		&perActionPolicy{spawnPlan: policy.DecisionAllow},
		oc.reporter,
		runtimewiring.Config{},
		orchestrator.WithGoalAnalyzer(tc190StaticAnswerAnalyzer{}),
		orchestrator.WithAnswerer(tc190StaticAnswerer{answer: fullAnswer}),
	)
	if err := answerOrch.BeginGoal(ctx, msg.Goal); err != nil {
		t.Fatalf("TC-190-02: BeginGoal failed: %v", err)
	}

	chunk1 := bot.awaitPost(t, "6000-rune chunk 1")
	chunk2 := bot.awaitPost(t, "6000-rune chunk 2")

	select {
	case extra := <-bot.postCh:
		t.Fatalf("TC-190-02: expected exactly 2 chunked POSTs, got unexpected 3rd POST: %+v", extra)
	default:
	}

	var reassembled strings.Builder
	for idx, post := range []tc190SentMessage{chunk1, chunk2} {
		if post.ChatID != "998877" {
			t.Errorf("TC-190-02: chunk %d chat_id = %q, want 998877", idx+1, post.ChatID)
		}
		if !utf8.ValidString(post.WireText) {
			t.Errorf("TC-190-02: chunk %d is not valid UTF-8", idx+1)
		}
		if rc := utf8.RuneCountInString(post.WireText); rc > telegram.MaxTelegramMessageRunes || rc == 0 {
			t.Errorf("TC-190-02: chunk %d rune length = %d, want 1..%d", idx+1, rc, telegram.MaxTelegramMessageRunes)
		}
		if strings.Contains(post.WireText, `"payload"`) || strings.Contains(post.WireText, `"sig"`) {
			t.Errorf("TC-190-02: chunk %d contains envelope JSON markers", idx+1)
		}
		reassembled.WriteString(post.WireText)
	}
	if reassembled.String() != fullAnswer {
		t.Fatalf("TC-190-02: concatenated chunks length=%d runes, want exact match to 6000-rune fullAnswer",
			utf8.RuneCountInString(reassembled.String()))
	}
	if stdoutBuf.String() != "" {
		t.Errorf("TC-190-02: unexpected stdout output %q", stdoutBuf.String())
	}

	// Verify envelope mode with any of the 5 crypto keys (or CHAT_ID) unset still fails fast.
	keys := tc190GenFullKeys(t)
	fullEnvelopeVars := map[string]string{
		EnvInbound:             "telegram",
		EnvTelegramAuthMode:    "envelope",
		EnvTelegramBotToken:    "190002:ENV_TOKEN",
		EnvTelegramBaseURL:     bot.srv.URL,
		EnvTelegramChatID:      "998877",
		EnvTelegramSigningKey:  hex.EncodeToString(keys.opEdPub),
		EnvTelegramX25519Pub:   hex.EncodeToString(keys.opXPub[:]),
		EnvTelegramOrchPriv:    hex.EncodeToString(keys.orchXPriv[:]),
		EnvTelegramOrchEdPriv:  hex.EncodeToString(keys.orchEdPriv),
		EnvTelegramOpX25519Pub: hex.EncodeToString(keys.opReplyPub[:]),
	}
	for _, requiredVar := range []string{
		EnvTelegramSigningKey,
		EnvTelegramX25519Pub,
		EnvTelegramOrchPriv,
		EnvTelegramOrchEdPriv,
		EnvTelegramOpX25519Pub,
		EnvTelegramChatID,
	} {
		requiredVar := requiredVar
		t.Run("envelope_missing_"+requiredVar, func(t *testing.T) {
			_, _, ferr := inboundFromEnv(context.Background(), func(k string) string {
				if k == requiredVar {
					return ""
				}
				return fullEnvelopeVars[k]
			}, nil, audit.NewFakeSink(), nil, nil)
			if ferr == nil {
				t.Fatalf("TC-190-02: envelope mode succeeded with %s unset, want fail-fast error", requiredVar)
			}
			if !strings.Contains(ferr.Error(), requiredVar) {
				t.Errorf("TC-190-02: error %q does not mention missing %s", ferr.Error(), requiredVar)
			}
		})
	}
}
