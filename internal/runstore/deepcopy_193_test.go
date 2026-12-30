package runstore_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/runstore"
)

// TC-193-04: FileStore deep-copies Record slices (Plan, Attempts, Pending) on Save,
// Load, and ListInFlight so caller memory mutations never alias FileStore's index.
func TestTC193_04_FileStoreDeepCopyIsolation(t *testing.T) {
	dir := t.TempDir()
	store, err := runstore.NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	origPlan := json.RawMessage(`{"goal_id":"g-deep","steps":["a","b"]}`)
	origTime := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	inputPlan := append(json.RawMessage(nil), origPlan...)
	inputAttempts := []runstore.AttemptState{
		{
			TaskID:    "task-1",
			Attempt:   1,
			Status:    runstore.StatusRunning,
			Detail:    "initial-detail",
			UpdatedAt: origTime,
		},
	}
	inputPending := []runstore.PendingApproval{
		{
			TaskID:      "task-1",
			Reason:      "initial-reason",
			RequestedAt: origTime,
			Escalated:   false,
		},
	}

	if err := store.Save(runstore.Record{
		GoalID:   "g-deep",
		Goal:     "verify deep copy",
		Plan:     inputPlan,
		Attempts: inputAttempts,
		Pending:  inputPending,
		Status:   runstore.StatusAwaitingApproval,
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Mutate caller input slices AFTER Save without calling Save again.
	inputPlan[0] = 'X'
	inputAttempts[0].Status = runstore.StatusFailed
	inputAttempts[0].Detail = "mutated-caller-input"
	inputPending[0].Escalated = true
	inputPending[0].Reason = "mutated-caller-input"

	// Load record and mutate all three returned slices in caller memory without Save.
	loaded1, ok, err := store.Load("g-deep")
	if err != nil || !ok {
		t.Fatalf("first Load = (ok=%v, err=%v)", ok, err)
	}
	if !bytes.Equal(loaded1.Plan, origPlan) {
		t.Fatalf("TC-193-04(a): post-Save input mutation leaked into Plan: got %q, want %q", loaded1.Plan, origPlan)
	}
	loaded1.Plan[0] = 'Z'
	loaded1.Attempts[0].Status = runstore.StatusCompleted
	loaded1.Attempts[0].Detail = "mutated-after-load"
	loaded1.Pending[0].Escalated = true
	loaded1.Pending[0].Reason = "mutated-after-load"

	// Second Load must return the original unmutated bytes and structs.
	loaded2, ok, err := store.Load("g-deep")
	if err != nil || !ok {
		t.Fatalf("second Load = (ok=%v, err=%v)", ok, err)
	}
	if !bytes.Equal(loaded2.Plan, origPlan) {
		t.Fatalf("TC-193-04(a): Load Plan mutated: got %q, want %q", loaded2.Plan, origPlan)
	}
	if len(loaded2.Attempts) != 1 || loaded2.Attempts[0].Status != runstore.StatusRunning || loaded2.Attempts[0].Detail != "initial-detail" {
		t.Fatalf("TC-193-04(a): Load Attempts mutated: got %+v", loaded2.Attempts)
	}
	if len(loaded2.Pending) != 1 || loaded2.Pending[0].Escalated || loaded2.Pending[0].Reason != "initial-reason" {
		t.Fatalf("TC-193-04(a): Load Pending mutated: got %+v", loaded2.Pending)
	}

	// Mutate ListInFlight output and verify subsequent Load is still untouched.
	inFlight, err := store.ListInFlight()
	if err != nil || len(inFlight) != 1 {
		t.Fatalf("ListInFlight = (%d, %v), want 1", len(inFlight), err)
	}
	inFlight[0].Plan[0] = 'Q'
	inFlight[0].Attempts[0].Detail = "mutated-inflight"
	inFlight[0].Pending[0].Escalated = true

	loaded3, ok, err := store.Load("g-deep")
	if err != nil || !ok {
		t.Fatalf("third Load = (ok=%v, err=%v)", ok, err)
	}
	if !bytes.Equal(loaded3.Plan, origPlan) || loaded3.Attempts[0].Detail != "initial-detail" || loaded3.Pending[0].Escalated {
		t.Fatalf("TC-193-04(a): ListInFlight slice mutation leaked into FileStore index: %+v", loaded3)
	}
}
