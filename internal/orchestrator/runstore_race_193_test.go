package orchestrator

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/policy"
	"github.com/tkdtaylor/agent-builder/internal/runstore"
	"github.com/tkdtaylor/agent-builder/internal/runtime"
)

type raceTestReporter struct {
	mu   sync.Mutex
	msgs []string
}

func (r *raceTestReporter) Report(_ context.Context, msg string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, msg)
	return nil
}

func (r *raceTestReporter) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.msgs)
}

type raceTestPolicy struct{}

func (raceTestPolicy) Decide(_ policy.DecideRequest) (policy.DecideResponse, error) {
	return policy.DecideResponse{Decision: policy.DecisionAllow}, nil
}

// TC-193-04: Concurrent SweepApprovalTimeouts and worker recordAttempt updates are
// race-free and never clobber AttemptState entries or PendingApproval escalations.
func TestTC193_04_ConcurrentSweepApprovalTimeoutsAndWorkerAttempts(t *testing.T) {
	store, err := runstore.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	const (
		goalID         = "goal-race-193"
		pendingCount   = 32
		workerCount    = 4
		tasksPerWorker = 25
		timeout        = time.Hour
	)

	baseTime := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	pending := make([]runstore.PendingApproval, pendingCount)
	for i := 0; i < pendingCount; i++ {
		// Stagger RequestedAt so each advancing sweep tick escalates one new item
		// and executes a live ListInFlight -> Save read-modify-write.
		pending[i] = runstore.PendingApproval{
			TaskID:      fmt.Sprintf("approval-task-%02d", i),
			Reason:      "requires operator review",
			RequestedAt: baseTime.Add(time.Duration(i) * time.Minute),
		}
	}

	if err := store.Save(runstore.Record{
		GoalID:  goalID,
		Goal:    "concurrent sweep and worker saves",
		Plan:    []byte(`{"goal_id":"goal-race-193"}`),
		Pending: pending,
		Status:  runstore.StatusAwaitingApproval,
	}); err != nil {
		t.Fatalf("seed Save: %v", err)
	}

	rep := &raceTestReporter{}
	orch := New(
		NewStructuredPlanner(DefaultRecipeName),
		raceTestPolicy{},
		rep,
		runtime.Config{},
		WithRunStore(store),
	)

	var wg sync.WaitGroup

	// 1 goroutine running SweepApprovalTimeouts across advancing clock ticks.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for tick := 0; tick < pendingCount; tick++ {
			sweepNow := baseTime.Add(timeout + time.Duration(tick)*time.Minute + time.Second)
			orch.SweepApprovalTimeouts(context.Background(), sweepNow, timeout)
		}
	}()

	// 4 worker goroutines concurrently recording running -> completed AttemptStates.
	for w := 0; w < workerCount; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < tasksPerWorker; j++ {
				taskID := fmt.Sprintf("worker-%d-task-%02d", workerID, j)
				orch.recordAttempt(goalID, taskID, runstore.StatusRunning, "started")
				orch.recordAttempt(goalID, taskID, runstore.StatusCompleted, "verified")
			}
		}(w)
	}

	wg.Wait()

	rec, ok, err := store.Load(goalID)
	if err != nil || !ok {
		t.Fatalf("Load(%s) = (ok=%v, err=%v)", goalID, ok, err)
	}

	if len(rec.Pending) != pendingCount {
		t.Fatalf("TC-193-04(b): Pending len = %d, want %d", len(rec.Pending), pendingCount)
	}
	for i, p := range rec.Pending {
		if !p.Escalated {
			t.Errorf("TC-193-04(b): Pending[%d] (%s) Escalated=false, want true", i, p.TaskID)
		}
	}
	if rep.count() != pendingCount {
		t.Errorf("TC-193-04(b): timeout reports = %d, want %d", rep.count(), pendingCount)
	}

	wantAttempts := workerCount * tasksPerWorker
	if len(rec.Attempts) != wantAttempts {
		t.Fatalf("TC-193-04(b): Attempts len = %d, want %d (lost update detected)", len(rec.Attempts), wantAttempts)
	}
	completedByTask := make(map[string]runstore.Status, len(rec.Attempts))
	for _, a := range rec.Attempts {
		completedByTask[a.TaskID] = a.Status
	}
	for w := 0; w < workerCount; w++ {
		for j := 0; j < tasksPerWorker; j++ {
			taskID := fmt.Sprintf("worker-%d-task-%02d", w, j)
			if st := completedByTask[taskID]; st != runstore.StatusCompleted {
				t.Errorf("TC-193-04(b): task %s final status = %q, want %q", taskID, st, runstore.StatusCompleted)
			}
		}
	}
}
