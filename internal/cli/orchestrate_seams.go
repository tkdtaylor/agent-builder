package cli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/channel/worker"
	"github.com/tkdtaylor/agent-builder/internal/envelope"
	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/recipe"
	runtimewiring "github.com/tkdtaylor/agent-builder/internal/runtime"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
	"github.com/tkdtaylor/agent-builder/internal/tasksource"
)

// generateSealKeyPair is the seam used to generate X25519 seal keypairs for the
// in-process v1 wire. Tests may override this variable to inject a failure without
// non-portable crypto/rand fault injection (SEC-001 fault-injection seam).
var generateSealKeyPair = envelope.GenerateKeyPair

// runWorker is the seam the orchestrate dispatch closure uses to run a per-worker
// runtime assembly (ADR 055 seam 2, task 119). Tests override it with a spy that
// records the Config.DispatchedTask the worker would have consumed, without
// launching a real sandbox.
var runWorker = runtimewiring.Run

// nonSealingSink wraps the shared fleet audit.Sink for per-worker Supervisor.Run
// calls so each worker appends serialized events onto the shared hash chain
// without prematurely sealing the sink when the first worker finishes (ADR 067,
// task 188). The orchestrator seals the underlying sink once in cleanup.
type nonSealingSink struct {
	inner audit.Sink
}

func (s nonSealingSink) Append(ev audit.AuditEvent) error {
	return s.inner.Append(ev)
}

func (s nonSealingSink) Seal() error {
	return nil
}

var (
	baseWorktreeLocksMu sync.Mutex
	baseWorktreeLocks   = make(map[string]*sync.Mutex)
)

// lockBaseWorktree acquires and returns the process-wide mutex for a base git
// worktree so concurrent git worktree add/remove/prune metadata calls against
// the same .git directory do not race on .git/config.lock or .git/worktrees.
// Worker execution itself runs outside this lock.
func lockBaseWorktree(baseWorktree string) *sync.Mutex {
	key := filepath.Clean(baseWorktree)
	baseWorktreeLocksMu.Lock()
	mu, ok := baseWorktreeLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		baseWorktreeLocks[key] = mu
	}
	baseWorktreeLocksMu.Unlock()
	mu.Lock()
	return mu
}

// prepareSubGoalWorktree provisions an isolated workspace per dispatched sub-goal
// (ADR 067, task 188):
//   - Completer-mode recipes (e.g. general-task) always allocate a dedicated
//     os.MkdirTemp directory so base.Worktree is never mutated or shared.
//   - Coding recipes allocate an ephemeral detached git worktree
//     (git -C <baseWorktree> worktree add --detach <subWorktree> HEAD) removed on
//     teardown (git worktree remove --force + os.RemoveAll). When base.Worktree is
//     empty or is a non-git test fixture directory without .git/HEAD, it preserves
//     base.Worktree unchanged so unit-test fixtures continue to work.
func prepareSubGoalWorktree(ctx context.Context, sub orchestrator.SubGoal, base runtimewiring.Config) (string, func(), error) {
	noop := func() {}
	if r, err := recipe.SelectRecipe(sub.RecipeName); err == nil && r.BlockWiring != nil && r.BlockWiring["executor_mode"] == "completer" {
		tmpDir, err := os.MkdirTemp("", "agent-builder-general-*")
		if err != nil {
			return "", noop, fmt.Errorf("orchestrate dispatch: create temp worktree for %q: %w", sub.Task.ID, err)
		}
		cleanup := func() {
			_ = os.RemoveAll(tmpDir)
		}
		return tmpDir, cleanup, nil
	}

	baseWorktree := strings.TrimSpace(base.Worktree)
	if baseWorktree == "" {
		return "", noop, nil
	}
	if _, err := os.Stat(filepath.Join(baseWorktree, ".git")); err != nil {
		return baseWorktree, noop, nil
	}
	if err := exec.CommandContext(ctx, "git", "-C", baseWorktree, "rev-parse", "--verify", "HEAD").Run(); err != nil {
		return baseWorktree, noop, nil
	}

	parentDir, err := os.MkdirTemp("", "agent-builder-worktree-*")
	if err != nil {
		return "", noop, fmt.Errorf("orchestrate dispatch: create worktree temp dir for %q: %w", sub.Task.ID, err)
	}
	subWorktree := filepath.Join(parentDir, filepath.Base(parentDir))

	wtMu := lockBaseWorktree(baseWorktree)
	addCmd := exec.CommandContext(ctx, "git", "-C", baseWorktree, "worktree", "add", "--detach", subWorktree, "HEAD")
	out, addErr := addCmd.CombinedOutput()
	wtMu.Unlock()
	if addErr != nil {
		_ = os.RemoveAll(parentDir)
		return "", noop, fmt.Errorf("orchestrate dispatch: git worktree add for %q: %w (%s)", sub.Task.ID, addErr, strings.TrimSpace(string(out)))
	}

	cleanup := func() {
		mu := lockBaseWorktree(baseWorktree)
		defer mu.Unlock()
		_ = exec.Command("git", "-C", baseWorktree, "worktree", "remove", "--force", subWorktree).Run()
		_ = os.RemoveAll(parentDir)
		_ = exec.Command("git", "-C", baseWorktree, "worktree", "prune").Run()
	}
	return subWorktree, cleanup, nil
}

// newTransportDispatch returns the live DispatchFunc for the orchestrate path. It
// round-trips every sub-goal through the worker envelope transport (ADR 048) before
// declaring the dispatch done:
//
//  1. Seal+sign the work-item and replay-check it against the ONE shared
//     work-item-direction ReplayCache (083 SEC-001) - a replayed work-item nonce is
//     rejected with envelope.ErrReplay and the worker never runs.
//  2. Run the worker through the existing per-worker runtime assembly (runtime.Run).
//  3. Seal+sign the worker's result and replay-check it against the ONE shared
//     result-direction ReplayCache (083 SEC-001) - closing the replay window on the
//     return path too. Both caches are long-lived (one per direction), never
//     reconstructed per dispatch.
//
// The X25519 seal keys for the in-process v1 wire (ADR 048) are generated once at
// assembly time - the seal layer provides confidentiality + tamper-evidence on the
// in-process hop; the long-lived, file-backed, fail-closed-checked key is the
// Ed25519 signing key (signingKey), which is what 083 SEC-003 guards.
//
// reporter receives a success or failure report for each dispatched sub-goal (ADR
// 055 seam 3, task 120): OK only when the worker returned nil; any error (gate
// failure, executor failure, or idle/no-op run) is reported as a failure and
// carries the sub-goal identity so the operator can see which sub-goal failed.
// A nil reporter silently discards the report (safe no-op).
//
// Returns a non-nil error if keypair generation fails (SEC-001: fail fast on
// crypto/rand failure rather than silently sealing under zero keys).
func newTransportDispatch(signingKey ed25519.PrivateKey, workItemCache, resultCache *envelope.ReplayCache, sink audit.Sink, logger *slog.Logger, reporter supervisor.Reporter) (orchestrator.DispatchFunc, error) {
	// Generate the X25519 seal keypairs for the in-process wire once. Both ends are
	// in-process, so the orchestrator owns both halves of the seal for v1.
	orchXPub, orchXPriv, err := generateSealKeyPair()
	if err != nil {
		return nil, fmt.Errorf("newTransportDispatch: generate seal keypair (orch): %w", err)
	}
	workerXPub, workerXPriv, err := generateSealKeyPair()
	if err != nil {
		return nil, fmt.Errorf("newTransportDispatch: generate seal keypair (worker): %w", err)
	}

	signPub := signingKey.Public().(ed25519.PublicKey)

	// Work-item direction: orchestrator -> worker.
	workItemSender := worker.NewWorkItemSender(worker.SenderConfig{
		EdPriv: signingKey, XPriv: orchXPriv, RecipPub: workerXPub, Logger: logger,
	})
	workItemReceiver := worker.NewWorkItemReceiver(worker.ReceiverConfig{
		SignPub: signPub, RecipPriv: workerXPriv, SenderPub: orchXPub,
		ReplayCache: workItemCache, // the ONE shared work-item cache (083 SEC-001)
		AuditSink:   sink, Logger: logger,
	})
	// Result direction: worker -> orchestrator. The worker signs results with the
	// same key material in the in-process v1 wire; a future out-of-process worker
	// supplies its own keypair without changing this seam.
	resultSender := worker.NewResultSender(worker.SenderConfig{
		EdPriv: signingKey, XPriv: workerXPriv, RecipPub: orchXPub, Logger: logger,
	})
	resultReceiver := worker.NewResultReceiver(worker.ReceiverConfig{
		SignPub: signPub, RecipPriv: orchXPriv, SenderPub: workerXPub,
		ReplayCache: resultCache, // the ONE shared result cache (083 SEC-001)
		AuditSink:   sink, Logger: logger,
	})

	dispatch := orchestrator.DispatchFunc(func(ctx context.Context, sub orchestrator.SubGoal, base runtimewiring.Config) error {
		// Fail fast: a blank task ID or Spec is a hard error - dispatching an
		// empty goal would silently no-op the worker and produce a false-OK result
		// (ADR 055 seam 2, task 119 TC-003; interacts with task 120 honest-result).
		if sub.Task.ID == "" {
			return fmt.Errorf("orchestrate dispatch: sub-goal has blank Task.ID - refusing to dispatch an empty goal")
		}
		if sub.Task.Spec == "" {
			return fmt.Errorf("orchestrate dispatch: sub-goal %q has blank Task.Spec - refusing to dispatch an empty goal", sub.Task.ID)
		}

		env, err := workItemSender.DispatchWorkItem(sub.Task)
		if err != nil {
			return fmt.Errorf("orchestrate dispatch: seal work-item for %q: %w", sub.Task.ID, err)
		}
		// Replay-check + verify against the SHARED work-item cache.
		if _, err := workItemReceiver.ReceiveWorkItem(env); err != nil {
			return fmt.Errorf("orchestrate dispatch: verify work-item for %q: %w", sub.Task.ID, err)
		}

		// Transport accepted the work-item - run the worker inside an isolated
		// per-sub-goal worktree (or dedicated temp directory for completer recipes)
		// and pass a non-sealing view of the shared fleet audit sink.
		var (
			subApprovalRequested bool
			capturedArtifact     string
			capturedOutputPath   string
		)
		runErr := func() error {
			subWorktree, cleanupWorktree, wtErr := prepareSubGoalWorktree(ctx, sub, base)
			if wtErr != nil {
				return wtErr
			}
			defer cleanupWorktree()

			cfg := base
			cfg.RecipeName = sub.RecipeName
			taskCopy := sub.Task
			cfg.DispatchedTask = &taskCopy
			cfg.Worktree = subWorktree
			if sink != nil && cfg.AuditSink == nil {
				cfg.AuditSink = nonSealingSink{inner: sink}
			}
			origOnRequireApproval := cfg.OnRequireApproval
			cfg.OnRequireApproval = func(t supervisor.Task, reason string) {
				subApprovalRequested = true
				if origOnRequireApproval != nil {
					origOnRequireApproval(t, reason)
				}
			}
			var workerStdout bytes.Buffer
			err := runWorker(ctx, cfg, &workerStdout)
			if err == nil && !subApprovalRequested {
				if r, rerr := recipe.SelectRecipe(sub.RecipeName); rerr == nil && r.BlockWiring != nil && r.BlockWiring["executor_mode"] == "completer" {
					outPath := strings.TrimSpace(cfg.OutputFile)
					if outPath == "" {
						outPath = strings.TrimSpace(os.Getenv(runtimewiring.EnvOutputFile))
					}
					capturedOutputPath = outPath
					if subWorktree != "" {
						if data, readErr := os.ReadFile(filepath.Join(subWorktree, "result.md")); readErr == nil {
							capturedArtifact = strings.TrimSpace(string(data))
						}
					}
					if capturedArtifact == "" && outPath != "" {
						if data, readErr := os.ReadFile(outPath); readErr == nil {
							capturedArtifact = strings.TrimSpace(string(data))
						}
					}
					if capturedArtifact == "" {
						capturedArtifact = extractWorkerArtifactStdout(workerStdout.String())
					}
				}
			}
			return err
		}()

		// Seal+sign the worker's REAL result (ADR 055 seam 3, task 120): OK only
		// when the worker returned nil without halting for human approval. Any error
		// (gate failure, executor failure, or an idle/no-op run) or approval pause is
		// carried as OK:false - never masked as a completed run.
		result := supervisor.Result{OK: runErr == nil && !subApprovalRequested}

		// Replay-check the worker's result envelope against the SHARED result cache,
		// closing the replay window on the return path.
		resEnv, err := resultSender.DispatchResult(result)
		if err != nil {
			return fmt.Errorf("orchestrate dispatch: seal result for %q: %w", sub.Task.ID, err)
		}
		if _, err := resultReceiver.ReceiveResult(resEnv); err != nil {
			return fmt.Errorf("orchestrate dispatch: verify result for %q: %w", sub.Task.ID, err)
		}

		// Report the real outcome to the operator (ADR 055 seam 3, task 120).
		// When subApprovalRequested is true, dispatchOne emits the approval prompt
		// directly instead of a false completion notice.
		if reporter != nil && !subApprovalRequested {
			var reportText string
			if runErr == nil {
				switch {
				case capturedOutputPath != "" && capturedArtifact != "":
					reportText = fmt.Sprintf("worker completed sub-goal %q (output: %s)\n%s", sub.Task.ID, capturedOutputPath, capturedArtifact)
				case capturedArtifact != "":
					reportText = fmt.Sprintf("worker completed sub-goal %q\n%s", sub.Task.ID, capturedArtifact)
				default:
					reportText = fmt.Sprintf("worker completed sub-goal %q", sub.Task.ID)
				}
			} else {
				reportText = fmt.Sprintf("worker failed sub-goal %q: %v", sub.Task.ID, runErr)
			}
			_ = reporter.Report(ctx, reportText)
		}

		return runErr
	})
	return dispatch, nil
}

func extractWorkerArtifactStdout(raw string) string {
	var kept []string
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "run completed: task ") || strings.HasPrefix(trimmed, "artifact output: ") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// logReporter is the fallback outbound Reporter: it writes the rendered text to the
// given writer (task 098 wires a real outbound channel; this is the no-channel
// fallback so the orchestrator's approval/result reports are never silently dropped).
//
// Concurrency (ADR 054 §1, task 112): the async control plane shares ONE Reporter
// across all concurrent goal actors - each actor's dispatchPlan calls Report. A
// plain io.Writer is not safe for concurrent writes, so Report serializes on a
// mutex. The writer is shared, but each Report is one atomic line.
type logReporter struct {
	mu *sync.Mutex
	w  io.Writer
}

func newLogReporter(w io.Writer) supervisor.Reporter {
	if w == nil {
		w = io.Discard
	}
	return logReporter{mu: &sync.Mutex{}, w: w}
}

func (r logReporter) Report(_ context.Context, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, err := fmt.Fprintln(r.w, text)
	return err
}

// EnvGoalSpec / EnvGoalID / EnvGoalRepo configure the single-goal env input the
// validation harness uses to feed a goal to the orchestrate subcommand without an
// inbound channel. Under the generalized inbound seam (ADR 054 §2) these are read by
// envMessageSource (router.go), which delivers AGENT_BUILDER_GOAL_SPEC as the first
// MsgNewGoal before any stdin line.
const (
	EnvGoalSpec = "AGENT_BUILDER_GOAL_SPEC"
	EnvGoalID   = "AGENT_BUILDER_GOAL_ID"
	EnvGoalRepo = "AGENT_BUILDER_GOAL_REPO"
)

// filepathJoin joins path elements (small helper to keep orchestrate.go's import set minimal).
func filepathJoin(elem ...string) string {
	return filepath.Join(elem...)
}

// reporterStatusWriter implements loop.StatusWriter by routing status reports
// through supervisor.Reporter instead of writing to a task file (REQ-130-01).
type reporterStatusWriter struct {
	reporter supervisor.Reporter
}

// WriteStatus formats a needs-human escalation report and sends it via w.reporter.
func (w *reporterStatusWriter) WriteStatus(taskID string, status tasksource.WritableStatus) (tasksource.StatusWriteResult, error) {
	switch status {
	case tasksource.WritableStatusDone, tasksource.WritableStatusBlocked, tasksource.WritableStatusNeedsHuman:
		// Valid status
	default:
		return tasksource.StatusWriteResult{}, fmt.Errorf("reporterStatusWriter: invalid writable status %q", status)
	}

	if w.reporter == nil {
		return tasksource.StatusWriteResult{}, fmt.Errorf("reporterStatusWriter: nil reporter")
	}

	// Format matches "needs-human: goal <taskID> escalated (<status>)" (TC-130-01)
	msg := fmt.Sprintf("needs-human: goal %s escalated (%s)", taskID, status)

	if err := w.reporter.Report(supervisor.WithGoalID(context.Background(), taskID), msg); err != nil {
		return tasksource.StatusWriteResult{}, fmt.Errorf("reporterStatusWriter: report failed: %w", err)
	}

	return tasksource.StatusWriteResult{
		Path:    "", // no file backed path
		Changed: true,
	}, nil
}
