package router

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/registry"
)

// TC-195-04: Sub-limit Usage resets after rolling Budget.Window elapses, and
// WindowStart persists and restores cleanly across SaveState, MergeAndSaveState,
// and LoadState.
func TestTC195_04_SubLimitUsageResetsAfterRollingBudgetWindow(t *testing.T) {
	fc := NewFakeClock(baseTime)
	cat := catalogWithEntries(cloudEntryBudget("entry-a", 2, 1, 3, time.Hour))
	r := NewWithClock(cat, fc, DefaultCooldown)

	// Record 2 dispatches in window 1 (Usage == 2 < Limit == 3).
	r.RecordDispatch("entry-a")
	r.RecordDispatch("entry-a")

	e, ok := cat.LookupEntry("entry-a")
	if !ok {
		t.Fatal("TC-195-04 entry-a missing from catalog")
	}
	if e.Usage != 2 {
		t.Fatalf("TC-195-04 Usage in window 1 = %d, want 2", e.Usage)
	}
	if !e.WindowStart.Equal(baseTime) {
		t.Fatalf("TC-195-04 WindowStart = %v, want %v", e.WindowStart, baseTime)
	}
	if e.Availability.Status != registry.AvailStatusAvailable {
		t.Fatalf("TC-195-04 Availability = %q, want %q", e.Availability.Status, registry.AvailStatusAvailable)
	}

	// Persist sub-limit state and restore into a second router before window expiry.
	statePath := filepath.Join(t.TempDir(), "window-state.json")
	if err := r.SaveState(statePath); err != nil {
		t.Fatalf("TC-195-04 SaveState failed: %v", err)
	}

	catRestored := catalogWithEntries(cloudEntryBudget("entry-a", 2, 1, 3, time.Hour))
	rRestored := NewWithClock(catRestored, fc, DefaultCooldown)
	if err := rRestored.LoadState(statePath); err != nil {
		t.Fatalf("TC-195-04 LoadState failed: %v", err)
	}
	restoredEntry, ok := catRestored.LookupEntry("entry-a")
	if !ok {
		t.Fatal("TC-195-04 entry-a missing after LoadState")
	}
	if restoredEntry.Usage != 2 || !restoredEntry.WindowStart.Equal(baseTime) {
		t.Fatalf("TC-195-04 restored Usage=%d WindowStart=%v, want 2 and %v", restoredEntry.Usage, restoredEntry.WindowStart, baseTime)
	}

	// Advance clock past the 1h rolling window (+61m).
	fc.Advance(61 * time.Minute)
	newWindowTime := fc.Now()

	// Select triggers rolling window auto-reset before counting new dispatches.
	selected, err := r.Select(RoutingSpec{MinCapability: 1})
	if err != nil {
		t.Fatalf("TC-195-04 Select after 61m failed: %v", err)
	}
	if selected.ID != "entry-a" {
		t.Fatalf("TC-195-04 Select = %q, want %q", selected.ID, "entry-a")
	}
	eAfterSelect, _ := cat.LookupEntry("entry-a")
	if eAfterSelect.Usage != 0 {
		t.Fatalf("TC-195-04 Usage immediately after window reset Select = %d, want 0", eAfterSelect.Usage)
	}

	// Dispatch twice in the new window: Usage must be 2 (available), NOT 4 (exhausted).
	r.RecordDispatch("entry-a")
	r.RecordDispatch("entry-a")

	eNewWindow, _ := cat.LookupEntry("entry-a")
	if eNewWindow.Usage != 2 {
		t.Fatalf("TC-195-04 Usage after 2 dispatches in new window = %d, want 2", eNewWindow.Usage)
	}
	if eNewWindow.Availability.Status != registry.AvailStatusAvailable {
		t.Fatalf("TC-195-04 Status = %q, want %q (sub-limit Usage must not carry over across expired window)", eNewWindow.Availability.Status, registry.AvailStatusAvailable)
	}
	if !eNewWindow.WindowStart.Equal(newWindowTime) {
		t.Fatalf("TC-195-04 new WindowStart = %v, want %v", eNewWindow.WindowStart, newWindowTime)
	}

	// Restored router from SaveState/LoadState also resets its persisted WindowStart after 61m.
	if _, err := rRestored.Select(RoutingSpec{MinCapability: 1}); err != nil {
		t.Fatalf("TC-195-04 restored Select after 61m failed: %v", err)
	}
	rRestored.RecordDispatch("entry-a")
	rRestored.RecordDispatch("entry-a")
	if err := rRestored.MergeAndSaveState(statePath); err != nil {
		t.Fatalf("TC-195-04 MergeAndSaveState after window expiry failed: %v", err)
	}
	restoredAfterMerge, _ := catRestored.LookupEntry("entry-a")
	if restoredAfterMerge.Usage != 2 || restoredAfterMerge.Availability.Status != registry.AvailStatusAvailable {
		t.Fatalf("TC-195-04 merged Usage=%d Status=%q, want 2 and available", restoredAfterMerge.Usage, restoredAfterMerge.Availability.Status)
	}
}
