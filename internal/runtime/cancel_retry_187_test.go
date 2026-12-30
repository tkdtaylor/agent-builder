package runtime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/recipe"
	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
	"github.com/tkdtaylor/agent-builder/internal/tasksource"
)

type blockingCancelExecutor187 struct {
	calls   atomic.Int32
	entered chan struct{}
	once    sync.Once
}

func (e *blockingCancelExecutor187) Run(ctx context.Context, _ supervisor.Task) (supervisor.Result, error) {
	e.calls.Add(1)
	e.once.Do(func() { close(e.entered) })
	select {
	case <-ctx.Done():
		return supervisor.Result{}, ctx.Err()
	case <-time.After(10 * time.Second):
		return supervisor.Result{}, errors.New("blockingCancelExecutor187: context was never cancelled")
	}
}

type recordingStatusWriter187 struct {
	mu               sync.Mutex
	needsHumanWrites int
}

func (w *recordingStatusWriter187) WriteStatus(taskID string, status tasksource.WritableStatus) (tasksource.StatusWriteResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if status == tasksource.WritableStatusNeedsHuman {
		w.needsHumanWrites++
	}
	return tasksource.StatusWriteResult{TaskID: taskID, NewStatus: string(status)}, nil
}

func (w *recordingStatusWriter187) countNeedsHuman() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.needsHumanWrites
}

func newTwoTierCancelHarness187(t *testing.T, runTimeout time.Duration) (*supervisor.Supervisor, *blockingCancelExecutor187, *registry.Catalog, *recordingStatusWriter187) {
	t.Helper()

	cat := registry.NewCatalog()
	cat.RegisterEntry(registry.RegistryEntry{
		ID:             "tier-1",
		Harness:        registry.HarnessClaudeCLI,
		CapabilityTier: 1,
		CostWeight:     1,
		SecretRef:      "secret-1",
		Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
	})
	cat.RegisterEntry(registry.RegistryEntry{
		ID:             "tier-2",
		Harness:        registry.HarnessClaudeCLI,
		CapabilityTier: 2,
		CostWeight:     2,
		SecretRef:      "secret-2",
		Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
	})

	blockingExec := &blockingCancelExecutor187{
		entered: make(chan struct{}),
	}

	origCatalog := buildCatalog
	origExec := buildExecutorForEntry
	t.Cleanup(func() {
		buildCatalog = origCatalog
		buildExecutorForEntry = origExec
	})
	buildCatalog = func(_ Config) (*registry.Catalog, error) {
		return cat, nil
	}
	buildExecutorForEntry = func(_ registry.RegistryEntry, _ Config) (supervisor.Executor, error) {
		return blockingExec, nil
	}

	cfg := Config{
		MaxAttempts: 3,
		Worktree:    "/work/agent-builder",
	}
	spec := recipe.RoutingSpec{MinCapability: 1, SensitivityHint: recipe.SensitivityNone}
	policy, initialExec, rtr, err := buildRetryPolicyAndRouter(spec, cfg)
	if err != nil {
		t.Fatalf("buildRetryPolicyAndRouter: %v", err)
	}
	_ = rtr

	sw := &recordingStatusWriter187{}
	inBox := retryingInBoxLoop{
		executor:      initialExec,
		gate:          fakeGate{verdict: passingVerdict()},
		worktree:      cfg.Worktree,
		launcher:      "containment/execution-box/run.sh",
		statusWriter:  sw,
		policy:        policy,
		publisher:     fakePublisher{},
		publishRemote: "origin",
	}

	opts := []supervisor.Option{
		supervisor.WithTask(supervisor.Task{
			ID:   "187",
			Repo: "agent-builder",
			Spec: "docs/tasks/backlog/187-sandboxed-per-command-execution.md",
		}),
		supervisor.WithContainmentBox(ctx155Box{}),
		supervisor.WithInBoxLoop(inBox),
	}
	if runTimeout > 0 {
		opts = append(opts, supervisor.WithRunTimeout(runTimeout))
	}
	return supervisor.New(opts...), blockingExec, cat, sw
}

// TC-187-06: Cancelled or timed-out runs return immediately without consuming
// retry attempts, escalating to tier-2, or marking the task needs-human.
func TestTC187_06_CancelledOrTimedOutRunStopsRetriesWithoutEscalationOrNeedsHuman(t *testing.T) {
	t.Run("subcase_A_caller_cancel", func(t *testing.T) {
		sup, execSpy, cat, sw := newTwoTierCancelHarness187(t, 0)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		errCh := make(chan error, 1)
		go func() { errCh <- sup.Run(ctx) }()

		select {
		case <-execSpy.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("TC-187-06A: executor was never entered")
		}

		cancel()

		var runErr error
		select {
		case runErr = <-errCh:
		case <-time.After(3 * time.Second):
			t.Fatal("TC-187-06A: Supervisor.Run did not return promptly after cancel")
		}

		if !errors.Is(runErr, supervisor.ErrRunCancelled) {
			t.Fatalf("TC-187-06A: Supervisor.Run err = %v, want ErrRunCancelled", runErr)
		}
		if got := execSpy.calls.Load(); got != 1 {
			t.Fatalf("TC-187-06A: total executor invocations = %d, want 1 (must not retry on cancel)", got)
		}
		tier2, ok := cat.LookupEntry("tier-2")
		if !ok {
			t.Fatal("tier-2 missing from catalog")
		}
		if tier2.Usage != 0 {
			t.Fatalf("TC-187-06A: tier-2 Usage = %d, want 0 (must not escalate on cancel)", tier2.Usage)
		}
		if writes := sw.countNeedsHuman(); writes != 0 {
			t.Fatalf("TC-187-06A: needs-human writes = %d, want 0", writes)
		}
	})

	t.Run("subcase_B_wall_clock_timeout", func(t *testing.T) {
		sup, execSpy, cat, sw := newTwoTierCancelHarness187(t, 50*time.Millisecond)

		errCh := make(chan error, 1)
		go func() { errCh <- sup.Run(context.Background()) }()

		select {
		case <-execSpy.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("TC-187-06B: executor was never entered")
		}

		var runErr error
		select {
		case runErr = <-errCh:
		case <-time.After(3 * time.Second):
			t.Fatal("TC-187-06B: Supervisor.Run did not return promptly after 50ms RunTimeout")
		}

		if !errors.Is(runErr, supervisor.ErrRunTimedOut) {
			t.Fatalf("TC-187-06B: Supervisor.Run err = %v, want ErrRunTimedOut", runErr)
		}
		if got := execSpy.calls.Load(); got != 1 {
			t.Fatalf("TC-187-06B: total executor invocations = %d, want 1 (must not retry on timeout)", got)
		}
		tier2, ok := cat.LookupEntry("tier-2")
		if !ok {
			t.Fatal("tier-2 missing from catalog")
		}
		if tier2.Usage != 0 {
			t.Fatalf("TC-187-06B: tier-2 Usage = %d, want 0 (must not escalate on timeout)", tier2.Usage)
		}
		if writes := sw.countNeedsHuman(); writes != 0 {
			t.Fatalf("TC-187-06B: needs-human writes = %d, want 0", writes)
		}
	})
}
