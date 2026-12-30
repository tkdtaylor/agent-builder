package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	runtimewiring "github.com/tkdtaylor/agent-builder/internal/runtime"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

type tc194ErrMessageSource struct {
	err error
}

func (s tc194ErrMessageSource) Next() (supervisor.Message, bool, error) {
	return supervisor.Message{}, false, s.err
}

type tc194ErrReader struct {
	err error
}

func (r tc194ErrReader) Read([]byte) (int, error) {
	return 0, r.err
}

// TC-194-01: runDaemonWith with /dev/null stdin and AGENT_BUILDER_SCHEDULE_PATH stays
// alive for scheduled ticks and shuts down without deadlock on cancel or source error.
func TestTC194_01_DaemonHeadlessStdinWithSchedulerAndSourceErrorNoDeadlock(t *testing.T) {
	t.Run("a_headless_stdin_eof_fires_scheduled_goal_and_shuts_down_cleanly", func(t *testing.T) {
		lockPath := filepath.Join(t.TempDir(), "daemon.lock")
		t.Setenv(EnvDaemonLock, lockPath)
		t.Setenv(EnvInbound, inboundEnv)
		t.Setenv(EnvGoalSpec, "")
		t.Setenv(EnvSchedulePath, writeSchedule(t, `{"entries":[{"goal":"coding-agent: scheduled headless task","every":"25ms"}]}`))

		dispatchedCh := make(chan string, 16)
		ov := daemonAssembleOK(t)
		ov.source = nil
		ov.messageSource = nil
		ov.dispatch = func(_ context.Context, sub orchestrator.SubGoal, _ runtimewiring.Config) error {
			select {
			case dispatchedCh <- sub.Task.Spec:
			default:
			}
			return nil
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var stdout, stderr bytes.Buffer
		done := make(chan int, 1)
		go func() {
			done <- runDaemonWith(Config{
				Stdin:  strings.NewReader(""),
				Stdout: &stdout,
				Stderr: &stderr,
			}, nil, ctx, ov)
		}()

		select {
		case spec := <-dispatchedCh:
			if !strings.Contains(spec, "scheduled headless task") {
				t.Fatalf("TC-194-01(a): dispatched spec = %q, want scheduled goal text", spec)
			}
		case code := <-done:
			t.Fatalf("TC-194-01(a): daemon exited early (%d) on /dev/null stdin before scheduled entry fired; stderr=%q", code, stderr.String())
		case <-time.After(2 * time.Second):
			t.Fatal("TC-194-01(a): timed out waiting for scheduled goal to fire under /dev/null stdin")
		}

		cancel()

		select {
		case code := <-done:
			if code != ExitOK {
				t.Fatalf("TC-194-01(a): exit = %d, want ExitOK (0); stderr=%q", code, stderr.String())
			}
		case <-time.After(2 * time.Second):
			t.Fatal("TC-194-01(a): daemon did not exit within 2s after ctx cancel")
		}

		if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
			t.Errorf("TC-194-01(a): lock file %q not removed on shutdown: stat err=%v", lockPath, err)
		}
	})

	t.Run("b_primary_source_hard_error_cancels_loop_unblocks_scheduler_and_exits_generic", func(t *testing.T) {
		for _, mode := range []string{"injected_source_error", "stdin_reader_error"} {
			t.Run(mode, func(t *testing.T) {
				lockPath := filepath.Join(t.TempDir(), "daemon.lock")
				t.Setenv(EnvDaemonLock, lockPath)
				t.Setenv(EnvInbound, inboundEnv)
				t.Setenv(EnvGoalSpec, "")
				t.Setenv(EnvSchedulePath, writeSchedule(t, `{"entries":[{"goal":"coding-agent: hourly job","every":"1h"}]}`))

				ov := daemonAssembleOK(t)
				ov.source = nil
				cfg := Config{
					Stdout: &bytes.Buffer{},
					Stderr: &bytes.Buffer{},
				}
				if mode == "injected_source_error" {
					ov.messageSource = tc194ErrMessageSource{err: errors.New("primary transport I/O error")}
				} else {
					ov.messageSource = nil
					cfg.Stdin = tc194ErrReader{err: errors.New("stdin read I/O failure")}
				}

				// Parent context is never cancelled; runDaemonWith must cancel its derived
				// loopCtx so <-scheduler.Done() unblocks without deadlocking.
				done := make(chan int, 1)
				go func() {
					done <- runDaemonWith(cfg, nil, context.Background(), ov)
				}()

				select {
				case code := <-done:
					if code != ExitGeneric {
						t.Fatalf("TC-194-01(b) [%s]: exit = %d, want ExitGeneric (%d)", mode, code, ExitGeneric)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("TC-194-01(b) [%s]: runDaemonWith deadlocked waiting on scheduler.Done()", mode)
				}

				if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
					t.Errorf("TC-194-01(b) [%s]: lock file not removed after source error: %v", mode, err)
				}
			})
		}
	})
}

// TC-194-02: daemon with blocking open stdin pipe shuts down promptly on ctx cancel / SIGTERM.
func TestTC194_02_DaemonBlockingStdinPipeShutsDownPromptlyOnCancel(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "daemon.lock")
	t.Setenv(EnvDaemonLock, lockPath)
	t.Setenv(EnvInbound, inboundEnv)
	t.Setenv(EnvGoalSpec, "")
	t.Setenv(EnvSchedulePath, "")

	pr, pw := io.Pipe()
	t.Cleanup(func() {
		_ = pw.Close()
		_ = pr.Close()
	})

	ov := daemonAssembleOK(t)
	ov.source = nil
	ov.messageSource = nil

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runDaemonWith(Config{
			Stdin:  pr,
			Stdout: &stdout,
			Stderr: &stderr,
		}, nil, ctx, ov)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case code := <-done:
		if code != ExitOK {
			t.Fatalf("TC-194-02: exit = %d, want ExitOK (0); stderr=%q", code, stderr.String())
		}
	case <-time.After(1 * time.Second):
		t.Fatal("TC-194-02: runDaemonWith hung on blocking stdin pipe past 1s after ctx cancel")
	}

	if !strings.Contains(stdout.String(), "graceful shutdown complete") {
		t.Errorf("TC-194-02: stdout = %q, want graceful shutdown message", stdout.String())
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Errorf("TC-194-02: lock file not removed on graceful shutdown: %v", err)
	}
}
