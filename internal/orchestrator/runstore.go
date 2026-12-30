package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/runstore"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// This file holds the durable run-journal (ADR 065, task 168) integration: the
// write side (persistPlanRecord, recordAttempt, finalizeGoalStatus) and the
// crash-recovery read side (RehydrateInFlight, ResumeFromRecord). Every write is
// opt-in behind an explicit `o.runStore != nil` guard, so an Orchestrator built
// without WithRunStore behaves byte-for-byte as before this task.

// persistPlanRecord durably records an admitted plan as a StatusRunning Record
// before dispatch, so a crash after admission can rehydrate and resume it.
func (o *Orchestrator) persistPlanRecord(ctx context.Context, plan Plan) {
	o.persistPlanRecordWithStatus(ctx, plan, runstore.StatusRunning)
}

// persistPlanRecordWithStatus durably records an admitted plan with the supplied
// Status (StatusRunning when dispatching, StatusAwaitingApproval when paused at
// pauseForApproval). The plan is marshaled to JSON so runstore never needs the
// orchestrator's plan type (leaf discipline). Best-effort: a marshal or Save
// failure is reported, not fatal. Nil runStore is a no-op.
func (o *Orchestrator) persistPlanRecordWithStatus(ctx context.Context, plan Plan, status runstore.Status) {
	if o.runStore == nil {
		return
	}
	planJSON, err := json.Marshal(plan)
	if err != nil {
		_ = o.reporter.Report(ctx, fmt.Sprintf("run-journal: marshal plan %q: %v", plan.GoalID, err))
		return
	}
	o.runStoreMu.Lock()
	defer o.runStoreMu.Unlock()
	// Preserve the goal-level re-plan attempt counter (task 169) across the fresh
	// plan a re-plan iteration admits; a new plan resets Attempts (sub-goal state)
	// but the goal-level Attempt budget must carry forward.
	var attempt int
	if prev, ok, _ := o.runStore.Load(plan.GoalID); ok {
		attempt = prev.Attempt
	}
	if err := o.runStore.Save(runstore.Record{
		GoalID:  plan.GoalID,
		Goal:    plan.Goal,
		Plan:    planJSON,
		Status:  status,
		Attempt: attempt,
	}); err != nil {
		_ = o.reporter.Report(ctx, fmt.Sprintf("run-journal: persist plan %q: %v", plan.GoalID, err))
	}
}

func (o *Orchestrator) setRecordStatus(goalID string, status runstore.Status) {
	if o.runStore == nil {
		return
	}
	o.runStoreMu.Lock()
	defer o.runStoreMu.Unlock()
	rec, ok, err := o.runStore.Load(goalID)
	if err != nil || !ok {
		return
	}
	rec.Status = status
	_ = o.runStore.Save(rec)
}

// recordAttempt records or updates the AttemptState for one sub-goal on the goal's
// Record. The before/after dispatch calls for a given (goalID, taskID) update the
// SAME logical attempt entry (matched by TaskID at Attempt 1) rather than appending
// a second one. The whole read-modify-write is guarded by runStoreMu so concurrent
// sub-goals of the same goal never lose an update. Nil runStore is a no-op.
func (o *Orchestrator) recordAttempt(goalID, taskID string, status runstore.Status, detail string) {
	if o.runStore == nil {
		return
	}
	o.runStoreMu.Lock()
	defer o.runStoreMu.Unlock()

	rec, ok, err := o.runStore.Load(goalID)
	if err != nil {
		return
	}
	if !ok {
		// No plan Record was persisted (e.g. resume against a store that never held
		// this goal); start from a minimal running record so attempts are still kept.
		rec = runstore.Record{GoalID: goalID, Status: runstore.StatusRunning}
	}

	updated := false
	for i := range rec.Attempts {
		if rec.Attempts[i].TaskID == taskID && rec.Attempts[i].Attempt == 1 {
			rec.Attempts[i].Status = status
			rec.Attempts[i].Detail = detail
			rec.Attempts[i].UpdatedAt = time.Now().UTC()
			updated = true
			break
		}
	}
	if !updated {
		rec.Attempts = append(rec.Attempts, runstore.AttemptState{
			TaskID:    taskID,
			Attempt:   1,
			Status:    status,
			Detail:    detail,
			UpdatedAt: time.Now().UTC(),
		})
	}
	_ = o.runStore.Save(rec)
}

// finalizeGoalStatus marks the goal terminal (StatusCompleted) once every sub-goal
// in the plan has a completed attempt, so a fully-succeeded goal drops out of
// ListInFlight. A goal with any non-completed sub-goal stays StatusRunning
// (in-flight, resumable). Nil runStore is a no-op.
func (o *Orchestrator) finalizeGoalStatus(plan Plan) {
	if o.runStore == nil {
		return
	}
	o.runStoreMu.Lock()
	defer o.runStoreMu.Unlock()

	rec, ok, err := o.runStore.Load(plan.GoalID)
	if err != nil || !ok {
		return
	}
	completed := make(map[string]bool, len(rec.Attempts))
	for _, a := range rec.Attempts {
		if a.Status == runstore.StatusCompleted {
			completed[a.TaskID] = true
		}
	}
	// Never downgrade a pause: a plan awaiting approval stays awaiting, even if the
	// sub-goals that DID run all completed (task 170).
	if rec.Status == runstore.StatusAwaitingApproval {
		return
	}
	allDone := len(plan.SubGoals) > 0
	for _, s := range plan.SubGoals {
		if !completed[s.Task.ID] {
			allDone = false
			break
		}
	}
	if allDone && rec.Status != runstore.StatusCompleted {
		rec.Status = runstore.StatusCompleted
		_ = o.runStore.Save(rec)
	}
}

// recordPendingApproval appends a PendingApproval for a sub-goal that hit the
// per-sub-goal run-task require_approval gate and marks the goal's Record
// StatusAwaitingApproval (ADR 065, task 170). Guarded by runStoreMu so concurrent
// sub-goals of the same plan never lose an update. Nil runStore is a no-op.
func (o *Orchestrator) recordPendingApproval(goalID, taskID, reason string) {
	if o.runStore == nil {
		return
	}
	o.runStoreMu.Lock()
	defer o.runStoreMu.Unlock()
	rec, ok, err := o.runStore.Load(goalID)
	if err != nil {
		return
	}
	if !ok {
		rec = runstore.Record{GoalID: goalID}
	}
	rec.Pending = append(rec.Pending, runstore.PendingApproval{
		TaskID:      taskID,
		Reason:      reason,
		RequestedAt: time.Now().UTC(),
	})
	rec.Status = runstore.StatusAwaitingApproval
	_ = o.runStore.Save(rec)
}

// planAwaitingApproval reports whether the plan's Record has been marked
// StatusAwaitingApproval by an earlier sub-goal's require_approval pause (task 170).
// Nil runStore or no record is false.
func (o *Orchestrator) planAwaitingApproval(goalID string) bool {
	if o.runStore == nil {
		return false
	}
	o.runStoreMu.Lock()
	defer o.runStoreMu.Unlock()
	rec, ok, err := o.runStore.Load(goalID)
	if err != nil || !ok {
		return false
	}
	return rec.Status == runstore.StatusAwaitingApproval
}

// HasPendingSubGoalApproval reports whether goalID currently has at least one
// unresolved sub-goal require_approval entry persisted in RunStore (task 189).
func (o *Orchestrator) HasPendingSubGoalApproval(goalID string) bool {
	if o.runStore == nil {
		return false
	}
	o.runStoreMu.Lock()
	defer o.runStoreMu.Unlock()
	rec, ok, err := o.runStore.Load(goalID)
	if err != nil || !ok {
		return false
	}
	return len(rec.Pending) > 0
}

// ResumeApproval resolves a paused sub-goal (tasks 171 and 189): it removes the
// matching PendingApproval and, on approved, re-dispatches that sub-goal plus
// any sibling sub-goals whose attempts were halted/unattempted due to the pause;
// on !approved, marks that sub-goal's attempt needs-human without dispatching.
// When no pending approval remains, the plan is finalized to a terminal status,
// projected into StatusRegistry, audited with ActionCompletion, and reported.
func (o *Orchestrator) ResumeApproval(ctx context.Context, goalID, taskID string, approved bool) error {
	ctx = supervisor.WithGoalID(ctx, goalID)
	if o.runStore == nil {
		return fmt.Errorf("orchestrator: ResumeApproval: no run store configured")
	}

	// 1. Remove the pending approval for taskID and snapshot current attempt states.
	o.runStoreMu.Lock()
	rec, ok, err := o.runStore.Load(goalID)
	if err != nil {
		o.runStoreMu.Unlock()
		return fmt.Errorf("orchestrator: ResumeApproval: load goal %q: %w", goalID, err)
	}
	if !ok {
		o.runStoreMu.Unlock()
		return fmt.Errorf("orchestrator: ResumeApproval: no record for goal %q", goalID)
	}
	found := false
	kept := make([]runstore.PendingApproval, 0, len(rec.Pending))
	for _, p := range rec.Pending {
		if p.TaskID == taskID {
			found = true
			continue
		}
		kept = append(kept, p)
	}
	if !found {
		o.runStoreMu.Unlock()
		return fmt.Errorf("orchestrator: ResumeApproval: no pending approval for goal %q task %q", goalID, taskID)
	}
	rec.Pending = kept
	hasMorePending := len(kept) > 0
	if approved && !hasMorePending {
		rec.Status = runstore.StatusRunning
	}
	planJSON := rec.Plan
	attemptStatus := make(map[string]runstore.Status, len(rec.Attempts))
	for _, a := range rec.Attempts {
		attemptStatus[a.TaskID] = a.Status
	}
	_ = o.runStore.Save(rec)
	o.runStoreMu.Unlock()

	var plan Plan
	hasPlan := len(planJSON) > 0 && json.Unmarshal(planJSON, &plan) == nil

	// 2. Resume (re-dispatch target and halted siblings) or abort (mark needs-human).
	if approved {
		if !hasPlan {
			var uerr error
			if len(planJSON) > 0 {
				uerr = json.Unmarshal(planJSON, &plan)
			} else {
				uerr = fmt.Errorf("empty plan payload")
			}
			return fmt.Errorf("orchestrator: ResumeApproval: unmarshal plan for goal %q: %w", goalID, uerr)
		}
		var target *SubGoal
		for i := range plan.SubGoals {
			if plan.SubGoals[i].Task.ID == taskID {
				target = &plan.SubGoals[i]
				break
			}
		}
		if target == nil {
			return fmt.Errorf("orchestrator: ResumeApproval: task %q not in plan for goal %q", taskID, goalID)
		}
		if err := o.configurePlanPolicy(plan); err != nil {
			o.registry.SetState(goalID, StateFailed)
			return fmt.Errorf("orchestrator: ResumeApproval: %w", err)
		}
		if hasMorePending {
			o.setRecordStatus(goalID, runstore.StatusRunning)
		}
		o.registry.SetState(goalID, StateDispatching)
		if _, derr := o.dispatchOne(ctx, plan, *target); derr != nil {
			o.registry.SetState(goalID, StateFailed)
			return fmt.Errorf("orchestrator: ResumeApproval: re-dispatch task %q: %w", taskID, derr)
		}

		// When no other sub-goal approvals remain and target did not re-enter
		// awaiting-approval, dispatch all remaining halted/unattempted siblings.
		if !hasMorePending && !o.planAwaitingApproval(goalID) {
			var siblings []SubGoal
			for _, s := range plan.SubGoals {
				if s.Task.ID == taskID {
					continue
				}
				st, recorded := attemptStatus[s.Task.ID]
				if !recorded || st == runstore.StatusRunning {
					siblings = append(siblings, s)
				}
			}
			if len(siblings) > 0 {
				denyAuditErrs := make([]error, len(siblings))
				var wg sync.WaitGroup
				wg.Add(len(siblings))
				for i := range siblings {
					go func(i int, sib SubGoal) {
						defer wg.Done()
						_, denyAuditErrs[i] = o.dispatchOne(ctx, plan, sib)
					}(i, siblings[i])
				}
				wg.Wait()
				for _, aerr := range denyAuditErrs {
					if aerr != nil {
						o.registry.SetState(goalID, StateFailed)
						return fmt.Errorf("orchestrator: ResumeApproval: audit spawn-decided deny: %w", aerr)
					}
				}
			}
		}
	} else {
		var targetRecipe string
		if hasPlan {
			for _, s := range plan.SubGoals {
				if s.Task.ID == taskID {
					targetRecipe = s.RecipeName
					break
				}
			}
		}
		o.recordAttempt(goalID, taskID, runstore.StatusNeedsHuman, "denied by operator")
		o.registry.SetSubGoal(goalID, SubGoalProgress{Name: taskID, Recipe: targetRecipe, State: "failed"})
		if !hasMorePending && hasPlan {
			for _, s := range plan.SubGoals {
				if s.Task.ID == taskID {
					continue
				}
				if st, recorded := attemptStatus[s.Task.ID]; recorded && st == runstore.StatusRunning {
					o.recordAttempt(goalID, s.Task.ID, runstore.StatusFailed, "halted: approval denied")
					o.registry.SetSubGoal(goalID, SubGoalProgress{Name: s.Task.ID, Recipe: s.RecipeName, State: "failed"})
				}
			}
		}
	}

	// 3. Finalize the plan when no pending approval remains.
	o.finalizeAfterApproval(ctx, goalID)
	return nil
}

// finalizeAfterApproval sets a terminal status, updates StatusRegistry, emits
// ActionCompletion, and reports once when a goal has no remaining pending approvals.
func (o *Orchestrator) finalizeAfterApproval(ctx context.Context, goalID string) {
	if o.runStore == nil {
		return
	}
	o.runStoreMu.Lock()
	rec, ok, err := o.runStore.Load(goalID)
	if err != nil || !ok {
		o.runStoreMu.Unlock()
		return
	}
	if len(rec.Pending) > 0 {
		// Still awaiting other approvals.
		rec.Status = runstore.StatusAwaitingApproval
		_ = o.runStore.Save(rec)
		o.runStoreMu.Unlock()
		if ctx.Err() == nil {
			o.registry.SetState(goalID, StateAwaitingApproval)
		}
		return
	}

	var plan Plan
	hasPlan := len(rec.Plan) > 0 && json.Unmarshal(rec.Plan, &plan) == nil

	anyUnresolved := false
	attemptByTask := make(map[string]runstore.AttemptState, len(rec.Attempts))
	for _, a := range rec.Attempts {
		attemptByTask[a.TaskID] = a
		if a.Status == runstore.StatusNeedsHuman || a.Status == runstore.StatusFailed {
			anyUnresolved = true
		}
	}

	allCompleted := false
	if hasPlan && len(plan.SubGoals) > 0 {
		allCompleted = true
		for _, s := range plan.SubGoals {
			a, exists := attemptByTask[s.Task.ID]
			if !exists || a.Status != runstore.StatusCompleted {
				allCompleted = false
				break
			}
		}
	} else if len(rec.Attempts) > 0 {
		allCompleted = true
		for _, a := range rec.Attempts {
			if a.Status != runstore.StatusCompleted {
				allCompleted = false
				break
			}
		}
	}

	var final runstore.Status
	switch {
	case anyUnresolved:
		final = runstore.StatusFailed
	case allCompleted:
		final = runstore.StatusCompleted
	default:
		final = runstore.StatusRunning
	}
	rec.Status = final
	_ = o.runStore.Save(rec)
	o.runStoreMu.Unlock()

	if final == runstore.StatusCompleted || final == runstore.StatusFailed {
		o.releasePlanPolicy(goalID)
		o.emitFleetEvent(audit.AuditEvent{Action: audit.ActionCompletion, TaskID: goalID, RunID: goalID})
		if ctx.Err() == nil {
			if final == runstore.StatusCompleted {
				o.registry.SetState(goalID, StateDone)
			} else {
				o.registry.SetState(goalID, StateFailed)
			}
		}
		reportMsg := fmt.Sprintf("Goal %q resolved after approval: %s", goalID, final)
		if hasPlan && len(plan.SubGoals) > 0 {
			res := buildPlanResultFromAttempts(plan, attemptByTask)
			reportMsg = fmt.Sprintf("%s\n%s", reportMsg, RenderPlanResult(res))
		}
		_ = o.reporter.Report(ctx, reportMsg)
	}
}

func buildPlanResultFromAttempts(plan Plan, attemptByTask map[string]runstore.AttemptState) PlanResult {
	outcomes := make([]SubGoalOutcome, len(plan.SubGoals))
	for i, s := range plan.SubGoals {
		a, exists := attemptByTask[s.Task.ID]
		switch {
		case exists && a.Status == runstore.StatusCompleted:
			detail := a.Detail
			if detail == "" {
				detail = "dispatched"
			}
			outcomes[i] = SubGoalOutcome{
				SubGoal: s.Task.Spec,
				Recipe:  s.RecipeName,
				Success: true,
				Detail:  detail,
			}
		case exists:
			detail := a.Detail
			if detail == "" {
				detail = string(a.Status)
			}
			outcomes[i] = SubGoalOutcome{
				SubGoal: s.Task.Spec,
				Recipe:  s.RecipeName,
				Success: false,
				Detail:  detail,
			}
		default:
			outcomes[i] = SubGoalOutcome{
				SubGoal: s.Task.Spec,
				Recipe:  s.RecipeName,
				Success: false,
				Detail:  "not dispatched",
			}
		}
	}
	return PlanResult{
		Goal:     plan.Goal,
		Outcomes: outcomes,
	}
}

type timeoutEscalation struct {
	goalID  string
	taskID  string
	elapsed time.Duration
}

// SweepApprovalTimeouts scans in-flight records for pending approvals older than
// timeout and escalates each over the Reporter exactly once (task 171). The
// per-pending Escalated flag makes a later sweep idempotent. The read-modify-write
// executes under runStoreMu so concurrent worker attempt updates cannot be clobbered,
// while Reporter calls execute outside the lock. now is injected so the sweep is
// testable with a fake clock. Nil runStore is a no-op.
func (o *Orchestrator) SweepApprovalTimeouts(ctx context.Context, now time.Time, timeout time.Duration) {
	if o.runStore == nil {
		return
	}

	var escalations []timeoutEscalation

	o.runStoreMu.Lock()
	records, err := o.runStore.ListInFlight()
	if err == nil {
		for _, rec := range records {
			changed := false
			for i := range rec.Pending {
				p := &rec.Pending[i]
				if p.Escalated {
					continue
				}
				elapsed := now.Sub(p.RequestedAt)
				if elapsed <= timeout {
					continue
				}
				p.Escalated = true
				changed = true
				escalations = append(escalations, timeoutEscalation{
					goalID:  rec.GoalID,
					taskID:  p.TaskID,
					elapsed: elapsed,
				})
			}
			if changed {
				_ = o.runStore.Save(rec)
			}
		}
	}
	o.runStoreMu.Unlock()

	for _, esc := range escalations {
		_ = o.reporter.Report(supervisor.WithGoalID(ctx, esc.goalID), fmt.Sprintf(
			"Approval timeout: goal %q task %q has awaited approval for %s, escalating to human",
			esc.goalID, esc.taskID, esc.elapsed.Round(time.Second)))
	}
}

// RehydrateInFlight returns every non-terminal run record in the store, so a fresh
// process (task 174's daemon) can discover the goals interrupted by a crash. It is
// a thin, documented wrapper over Store.ListInFlight naming the operation at the
// orchestrator layer.
func RehydrateInFlight(store runstore.Store) ([]runstore.Record, error) {
	return store.ListInFlight()
}

// ResumeFromRecord re-drives dispatch for a rehydrated StatusRunning record,
// re-dispatching ONLY sub-goals whose TaskID has no completed attempt in
// rec.Attempts. Records paused in StatusAwaitingApproval (or holding unresolved
// Pending approvals) are refused so a crash-restart never bypasses human approval.
func (o *Orchestrator) ResumeFromRecord(ctx context.Context, rec runstore.Record) (PlanResult, error) {
	ctx = supervisor.WithGoalID(ctx, rec.GoalID)
	if rec.Status == runstore.StatusAwaitingApproval || len(rec.Pending) > 0 {
		return PlanResult{}, fmt.Errorf("orchestrator: resume goal %q: plan is awaiting human approval", rec.GoalID)
	}

	var plan Plan
	if err := json.Unmarshal(rec.Plan, &plan); err != nil {
		return PlanResult{}, fmt.Errorf("orchestrator: resume goal %q: unmarshal plan: %w", rec.GoalID, err)
	}

	completed := make(map[string]bool, len(rec.Attempts))
	for _, a := range rec.Attempts {
		if a.Status == runstore.StatusCompleted {
			completed[a.TaskID] = true
		}
	}

	remaining := make([]SubGoal, 0, len(plan.SubGoals))
	for _, s := range plan.SubGoals {
		if !completed[s.Task.ID] {
			remaining = append(remaining, s)
		}
	}

	// Nothing left to do: the record is already fully completed. Finalize its status
	// (idempotent) and report the plan as done without dispatching anything.
	if len(remaining) == 0 {
		o.finalizeGoalStatus(plan)
		o.releasePlanPolicy(plan.GoalID)
		return PlanResult{Goal: plan.Goal}, nil
	}

	if err := o.configurePlanPolicy(plan); err != nil {
		o.registry.SetState(plan.GoalID, StateFailed)
		return PlanResult{}, err
	}

	return o.dispatchSubGoals(ctx, plan, remaining)
}

type planEnumerator interface {
	PendingPlans() []Plan
}

// RestorePendingPlan restores a plan-level awaiting-approval Plan into PlanStore
// during startup rehydration when PlanStore is in-memory and does not already hold
// the plan, so an inbound `approve <goalID>` can resume it via ResumeWithFold.
func (o *Orchestrator) RestorePendingPlan(plan Plan) {
	if o == nil || plan.GoalID == "" {
		return
	}
	if o.HasPendingPlan(plan.GoalID) {
		return
	}
	o.store.Put(plan)
	o.setPlanConsumed(plan.GoalID, false)
}

// PendingPlans returns all unconsumed plans currently held awaiting operator
// approval in PlanStore.
func (o *Orchestrator) PendingPlans() []Plan {
	if o == nil || o.store == nil {
		return nil
	}
	pe, ok := o.store.(planEnumerator)
	if !ok {
		return nil
	}
	all := pe.PendingPlans()
	out := make([]Plan, 0, len(all))
	for _, p := range all {
		if !o.isPlanConsumed(p.GoalID) {
			out = append(out, p)
		}
	}
	return out
}

// CancelRecord marks an existing non-terminal RunStore record for goalID as
// terminal failed on operator cancellation so a later daemon restart does not
// rehydrate a cancelled goal. Nil RunStore or unknown/terminal goal is a no-op.
func (o *Orchestrator) CancelRecord(goalID string) {
	if o == nil || o.runStore == nil {
		return
	}
	o.runStoreMu.Lock()
	defer o.runStoreMu.Unlock()
	rec, ok, err := o.runStore.Load(goalID)
	if err != nil || !ok {
		return
	}
	if rec.Status == runstore.StatusCompleted || rec.Status == runstore.StatusFailed {
		return
	}
	rec.Pending = nil
	rec.Status = runstore.StatusFailed
	_ = o.runStore.Save(rec)
	o.releasePlanPolicy(goalID)
}
