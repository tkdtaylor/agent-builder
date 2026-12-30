package orchestrator

import (
	"context"
	"errors"
	"fmt"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/runstore"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
	"github.com/tkdtaylor/agent-builder/internal/tasksource"
)

// ErrGoalAttemptsExhausted is the sentinel RunToCompletion returns (wrapped) when
// a goal still has a terminal sub-goal failure after maxAttempts goal-level
// re-plans. Callers match it with errors.Is.
var ErrGoalAttemptsExhausted = errors.New("orchestrator: goal attempts exhausted")

// HasPendingApproval reports whether any sub-goal outcome paused awaiting human
// approval (either hitting require_approval directly or skipped because an
// earlier sibling in the same plan paused for approval).
func (r PlanResult) HasPendingApproval() bool {
	for _, o := range r.Outcomes {
		if o.AwaitingApproval || o.Detail == "awaiting approval" || o.Detail == "paused: plan awaiting approval" {
			return true
		}
	}
	return false
}

// HasTerminalFailure reports whether the plan result carries at least one failed
// sub-goal outcome (the signal RunToCompletion folds and re-plans on). A
// fully-successful or empty (paused) result has none.
func (r PlanResult) HasTerminalFailure() bool {
	for _, o := range r.Outcomes {
		if !o.Success {
			return true
		}
	}
	return false
}

// FailureDetails returns the per-sub-goal failure detail text for every failed
// outcome, to be folded into the goal for the next re-plan. Each Detail is already
// the sub-goal's own failure text (set by dispatchOne from the dispatch/gate
// failure), so this reuses that convention rather than inventing a new format.
func (r PlanResult) FailureDetails() []string {
	var details []string
	for _, o := range r.Outcomes {
		if o.Success {
			continue
		}
		d := o.Detail
		if d == "" {
			d = "sub-goal failed"
		}
		details = append(details, d)
	}
	return details
}

// ConfirmAndPlanToCompletion runs a bounded, goal-level re-plan loop (ADR 065, task 179).
// When maxAttempts > 1:
//   - Loops up to maxAttempts attempts (resuming from persisted attempt in RunStore if present).
//   - Stops immediately if paused for plan-level or sub-goal approval (len(result.Outcomes) == 0 || result.HasPendingApproval()) or cancelled (ctx.Err() != nil).
//   - Stops immediately on full success (!result.HasTerminalFailure() && err == nil).
//   - On terminal failure with attempts remaining, folds failed sub-goal details into the original goal text,
//     updates Record.Attempt in RunStore, and re-plans.
//   - On exhausting all attempts, escalates once via statusWriter and Reporter, sets StateFailed, marks RunStore
//     Record.Status as StatusFailed, and returns ErrGoalAttemptsExhausted.
//
// When maxAttempts <= 1, it executes a single attempt with existing ConfirmAndPlan semantics.
func (o *Orchestrator) ConfirmAndPlanToCompletion(ctx context.Context, goal supervisor.Task, maxAttempts int) (PlanResult, error) {
	if maxAttempts <= 1 {
		return o.confirmAndPlanOnce(ctx, goal)
	}
	attempt := o.loadAttemptCount(goal.ID)
	return o.confirmAndPlanFromAttempt(ctx, goal, goal, attempt, maxAttempts, PlanResult{})
}

// ContinueAfterResumeFailure continues the bounded goal-level re-plan loop when an
// operator-approved plan attempt terminates with a sub-goal failure (task 189).
func (o *Orchestrator) ContinueAfterResumeFailure(ctx context.Context, goal supervisor.Task, firstResult PlanResult, maxAttempts int) (PlanResult, error) {
	if maxAttempts <= 1 || !firstResult.HasTerminalFailure() || firstResult.HasPendingApproval() {
		return firstResult, nil
	}
	attempt := o.loadAttemptCount(goal.ID)
	if attempt < 1 {
		attempt = 1
		o.saveAttemptCount(goal.ID, attempt)
	}
	currentGoal := goal
	if attempt < maxAttempts {
		currentGoal.Spec = FoldGoalText(goal.Spec, firstResult.FailureDetails())
	}
	return o.confirmAndPlanFromAttempt(ctx, goal, currentGoal, attempt, maxAttempts, firstResult)
}

func (o *Orchestrator) confirmAndPlanFromAttempt(ctx context.Context, baseGoal, currentGoal supervisor.Task, attempt, maxAttempts int, last PlanResult) (PlanResult, error) {
	for attempt < maxAttempts {
		if ctx.Err() != nil {
			return last, ctx.Err()
		}
		attempt++
		// Persist the attempt BEFORE dispatch so a crash mid-attempt does not let a
		// restart re-run past the configured budget.
		o.saveAttemptCount(baseGoal.ID, attempt)

		result, err := o.confirmAndPlanOnce(ctx, currentGoal)
		last = result
		if err != nil {
			// A hard error (not a plan-level sub-goal failure) is not retried here.
			return result, err
		}

		// If paused for plan-level approval, sub-goal approval, or cancelled,
		// return immediately without consuming further attempts or wiping Record.Pending.
		if len(result.Outcomes) == 0 || result.HasPendingApproval() || ctx.Err() != nil {
			return result, nil
		}

		if !result.HasTerminalFailure() {
			return result, nil
		}

		// Fold the failure detail into the base goal text (not the already-folded
		// text) so successive re-plans do not accrete stale detail from prior rounds.
		if attempt < maxAttempts {
			currentGoal.Spec = FoldGoalText(baseGoal.Spec, result.FailureDetails())
		}
	}

	o.escalateExhausted(ctx, baseGoal.ID, attempt)
	o.registry.SetState(baseGoal.ID, StateFailed)
	o.markRunStoreFailed(baseGoal.ID)
	return last, fmt.Errorf("%w: goal %q after %d attempts", ErrGoalAttemptsExhausted, baseGoal.ID, attempt)
}

// RunToCompletion runs a bounded, goal-level re-plan loop (ADR 065, task 169). It
// emits an intake audit event and delegates to ConfirmAndPlanToCompletion.
func (o *Orchestrator) RunToCompletion(ctx context.Context, goal supervisor.Task, maxAttempts int) (PlanResult, error) {
	o.emitFleetEvent(audit.AuditEvent{Action: audit.ActionGoalIntake, TaskID: goal.ID, RunID: goal.ID})
	return o.ConfirmAndPlanToCompletion(ctx, goal, maxAttempts)
}

// loadAttemptCount reads the persisted goal-level attempt counter, or 0 when no
// RunStore is configured or no prior record exists.
func (o *Orchestrator) loadAttemptCount(goalID string) int {
	if o.runStore == nil {
		return 0
	}
	o.runStoreMu.Lock()
	defer o.runStoreMu.Unlock()
	rec, ok, err := o.runStore.Load(goalID)
	if err != nil || !ok {
		return 0
	}
	return rec.Attempt
}

// saveAttemptCount persists the goal-level attempt counter, preserving the rest of
// the record. Best-effort; a nil RunStore is a no-op (in-memory counting only).
func (o *Orchestrator) saveAttemptCount(goalID string, attempt int) {
	if o.runStore == nil {
		return
	}
	o.runStoreMu.Lock()
	defer o.runStoreMu.Unlock()
	rec, ok, err := o.runStore.Load(goalID)
	if err != nil || !ok {
		rec = runstore.Record{GoalID: goalID, Status: runstore.StatusRunning}
	}
	rec.Attempt = attempt
	_ = o.runStore.Save(rec)
}

// markRunStoreFailed marks the goal record as StatusFailed and clears any pending
// approvals when a plan is rejected or retry attempts are exhausted. Best-effort;
// a nil RunStore is a no-op.
func (o *Orchestrator) markRunStoreFailed(goalID string) {
	if o.runStore == nil {
		return
	}
	o.runStoreMu.Lock()
	defer o.runStoreMu.Unlock()
	rec, ok, err := o.runStore.Load(goalID)
	if err != nil || !ok {
		rec = runstore.Record{GoalID: goalID}
	}
	rec.Pending = nil
	rec.Status = runstore.StatusFailed
	_ = o.runStore.Save(rec)
}

// escalateExhausted reports the goal's budget exhaustion over statusWriter (if configured)
// and Reporter, naming the goal ID, the attempt count, and the word "exhausted".
func (o *Orchestrator) escalateExhausted(ctx context.Context, goalID string, attempt int) {
	ctx = supervisor.WithGoalID(ctx, goalID)
	if o.statusWriter != nil {
		_, _ = o.statusWriter.WriteStatus(goalID, tasksource.WritableStatusNeedsHuman)
	}
	_ = o.reporter.Report(ctx, fmt.Sprintf(
		"Goal %q exhausted after %d attempts, escalating to human", goalID, attempt))
}
