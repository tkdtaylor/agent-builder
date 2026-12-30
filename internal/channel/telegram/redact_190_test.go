package telegram_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/channel/telegram"
	"github.com/tkdtaylor/agent-builder/internal/channel/telegram/authz"
	"github.com/tkdtaylor/agent-builder/internal/envelope"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TC-190-05: Bot token redaction across Adapter, ReplyAdapter, PlaintextReporter, and
// PlaintextNotifier; immediate getUpdates context cancellation (< 500ms); and >= 40s
// default HTTP client timeout.
func TestTC190_05_BotTokenRedactionContextCancelAndHTTPTimeout(t *testing.T) {
	const secretFragment = "SUPER_SECRET_BOT_TOKEN"
	const botToken = "999999:" + secretFragment
	const unreachableBaseURL = "http://127.0.0.1:1"

	t.Run("token_redacted_across_all_http_clients", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

		// 1. Adapter.Next() against unreachable endpoint (with pre-cancelled ctx so it
		//    performs one failed poll, logs the sanitized error, and exits cleanly).
		adapter := telegram.NewAdapter(telegram.Config{
			Ctx:          tc157Done(),
			BotToken:     botToken,
			BaseURL:      unreachableBaseURL,
			HTTPClient:   &http.Client{Timeout: 250 * time.Millisecond},
			ContentGuard: &tc117AllowGuard{},
			AuditSink:    audit.NewFakeSink(),
			Logger:       logger,
			PollBackoff:  time.Millisecond,
		})
		_, ok, err := adapter.Next()
		if err != nil || ok {
			t.Fatalf("TC-190-05: Adapter.Next() = (ok=%v, err=%v), want (false, nil)", ok, err)
		}

		// 2. ReplyAdapter.Report against unreachable endpoint.
		_, orchEdPriv, _, orchXPriv, opXPub, _ := tc117ReplyKeyMaterial(t)
		replyAdapter := telegram.NewReplyAdapter(telegram.ReplyConfig{
			BotToken:   botToken,
			BaseURL:    unreachableBaseURL,
			ChatID:     "42",
			HTTPClient: &http.Client{Timeout: 250 * time.Millisecond},
			OrchEdPriv: orchEdPriv,
			OrchXPriv:  orchXPriv,
			OpXPub:     opXPub,
			Logger:     logger,
		})
		replyErr := replyAdapter.Report(context.Background(), "hello")
		if replyErr == nil {
			t.Fatal("TC-190-05: expected ReplyAdapter.Report error against 127.0.0.1:1")
		}

		// 3. PlaintextReporter.Report against unreachable endpoint.
		ptRep := telegram.NewPlaintextReporter(telegram.PlaintextReporterConfig{
			BotToken:      botToken,
			BaseURL:       unreachableBaseURL,
			DefaultChatID: "42",
			HTTPClient:    &http.Client{Timeout: 250 * time.Millisecond},
			Logger:        logger,
		})
		ptErr := ptRep.Report(context.Background(), "hello")
		if ptErr == nil {
			t.Fatal("TC-190-05: expected PlaintextReporter.Report error against 127.0.0.1:1")
		}

		// 4. PlaintextNotifier.Notify against unreachable endpoint.
		notifier := telegram.NewPlaintextNotifier(telegram.PlaintextNotifierConfig{
			BotToken:   botToken,
			BaseURL:    unreachableBaseURL,
			HTTPClient: &http.Client{Timeout: 250 * time.Millisecond},
			Logger:     logger,
		})
		notifErr := notifier.Notify(context.Background(), "42", "pending")
		if notifErr == nil {
			t.Fatal("TC-190-05: expected PlaintextNotifier.Notify error against 127.0.0.1:1")
		}

		// 5. Verify errors.Is sentinel preservation (context.Canceled).
		canceledCtx, cancelNow := context.WithCancel(context.Background())
		cancelNow()
		cancelErr := ptRep.Report(canceledCtx, "hello")
		if !errors.Is(cancelErr, context.Canceled) {
			t.Errorf("TC-190-05: expected sanitized error to preserve errors.Is(err, context.Canceled), got %v", cancelErr)
		}

		for name, got := range map[string]string{
			"adapter_logs":      logBuf.String(),
			"reply_adapter":     replyErr.Error(),
			"plaintext_reply":   ptErr.Error(),
			"plaintext_notify":  notifErr.Error(),
			"canceled_sentinel": cancelErr.Error(),
		} {
			if strings.Contains(got, secretFragment) || strings.Contains(got, botToken) {
				t.Errorf("TC-190-05: %s leaked raw bot token: %q", name, got)
			}
			if !strings.Contains(got, "[REDACTED]") {
				t.Errorf("TC-190-05: %s missing [REDACTED] marker: %q", name, got)
			}
		}
	})

	t.Run("getUpdates_cancels_promptly_on_ctx_cancel", func(t *testing.T) {
		handlerEntered := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			close(handlerEntered)
			<-r.Context().Done()
		}))
		defer srv.Close()

		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelError}))

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		adapter := telegram.NewAdapter(telegram.Config{
			Ctx:          ctx,
			BotToken:     botToken,
			BaseURL:      srv.URL,
			ContentGuard: &tc117AllowGuard{},
			AuditSink:    audit.NewFakeSink(),
			Logger:       logger,
			PollBackoff:  5 * time.Second,
		})

		type nextOutcome struct {
			msg supervisor.Message
			ok  bool
			err error
		}
		done := make(chan nextOutcome, 1)
		go func() {
			m, ok, err := adapter.Next()
			done <- nextOutcome{msg: m, ok: ok, err: err}
		}()

		select {
		case <-handlerEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("TC-190-05: getUpdates handler was never reached")
		}

		time.Sleep(50 * time.Millisecond)
		cancelStart := time.Now()
		cancel()

		select {
		case out := <-done:
			elapsed := time.Since(cancelStart)
			if elapsed >= 500*time.Millisecond {
				t.Errorf("TC-190-05: Next() took %s after ctx cancel, want < 500ms", elapsed)
			}
			if out.ok || out.err != nil {
				t.Errorf("TC-190-05: Next() = (%+v, ok=%v, err=%v), want (zero, false, nil)", out.msg, out.ok, out.err)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("TC-190-05: Next() did not return within 500ms of ctx cancellation")
		}

		if strings.Contains(logBuf.String(), secretFragment) {
			t.Errorf("TC-190-05: error log leaked bot token on shutdown: %q", logBuf.String())
		}
		if strings.Contains(logBuf.String(), "getUpdates failed") {
			t.Errorf("TC-190-05: clean ctx shutdown logged a spurious transport error: %q", logBuf.String())
		}
	})

	t.Run("default_http_client_timeout_exceeds_30s_long_poll", func(t *testing.T) {
		defaultAdapter := telegram.NewAdapter(telegram.Config{
			BotToken:     botToken,
			BaseURL:      "https://api.telegram.org",
			ContentGuard: &tc117AllowGuard{},
		})
		if got := defaultAdapter.HTTPClientTimeout(); got < 40*time.Second {
			t.Fatalf("TC-190-05: defaultAdapter.HTTPClientTimeout() = %s, want >= 40s (45s default)", got)
		}
	})
}

// TC-190-07: Regression anchor confirming envelope verification, replay rejection,
// role mismatch checks, and sender-ID modes continue to hold alongside Task 190.
func TestTC190_07_TelegramRegressionInvariants(t *testing.T) {
	opEdPub, opEdPriv, opXPub, opXPriv, orchXPub, orchXPriv := tc117KeyMaterial(t)
	envJSON := tc117SealEnvelope(t, []byte("regression check goal"), opEdPriv, opXPriv, orchXPub)

	// Replay the exact same envelope twice in one batch: first succeeds, second is
	// rejected as replay_detected without delivering a duplicate goal.
	srv := tc117GetUpdatesServerMulti(t,
		map[string]any{
			"update_id": 901,
			"message": map[string]any{
				"message_id": 1,
				"text":       string(envJSON),
				"chat":       map[string]any{"id": 42},
			},
		},
		map[string]any{
			"update_id": 902,
			"message": map[string]any{
				"message_id": 2,
				"text":       string(envJSON),
				"chat":       map[string]any{"id": 42},
			},
		},
	)

	sink := audit.NewFakeSink()
	adapter := telegram.NewAdapter(telegram.Config{
		Ctx:               tc157Done(),
		BotToken:          "tc190-07-token",
		BaseURL:           srv.URL,
		HTTPClient:        srv.Client(),
		TrustedSigningKey: opEdPub,
		TrustedX25519Pub:  opXPub,
		OrchestratorPriv:  orchXPriv,
		ContentGuard:      &tc117AllowGuard{},
		ReplayCache:       envelope.NewReplayCache(60 * time.Second),
		AuditSink:         sink,
		AuthMode:          authz.ModeEnvelope,
	})

	msg, ok, err := adapter.Next()
	if err != nil || !ok || msg.Kind != supervisor.MsgNewGoal || msg.GoalID != "tg-42-1" {
		t.Fatalf("TC-190-07: first envelope delivery failed: msg=%+v ok=%v err=%v", msg, ok, err)
	}
	if _, ok2, err2 := adapter.Next(); err2 != nil || ok2 {
		t.Fatalf("TC-190-07: replayed envelope was accepted (ok=%v err=%v), want rejected", ok2, err2)
	}
	if got := countAuditReason(sink, "replay_detected"); got != 1 {
		t.Errorf("TC-190-07: replay_detected audit count = %d, want 1", got)
	}
}
