package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
	"github.com/tkdtaylor/agent-builder/internal/runstore"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// goalActor owns one goal's lifecycle for the duration of its in-flight life (ADR
// 054 §3/§4, task 115). It runs the orchestrator's Handle for the goal AND drains
// the goal's command mailbox at checkpoint boundaries, applying apply-info-at-
// checkpoint semantics to each MsgInfo:
//
//   - Queue, don't interrupt (ADR 054 §4): an info appends to the registry's
//     per-goal pending-info queue synchronously. This is the ONLY synchronous state
//     an info writes; it touches no running worker.
//   - Fold at the next checkpoint:
//   - while the goal is AwaitingApproval, the actor re-solicits approval so the
//     queued info is surfaced with the solicitation (the fold itself happens on
//     ResumeWithFold-approve, which re-plans the augmented goal — driven by the
//     operator/approval channel, L6).
//   - once the goal has dispatched (no upcoming natural checkpoint), the info
//     SPAWNS an amendment sub-goal `G/amend-N` carrying the info as its goal text,
//     gated through the NORMAL Handle → spawn-plan/spawn-worker + self-repo path.
//
// The actor NEVER cancels, restarts, or mutates a running worker in response to an
// info: the dispatch goroutines live inside Orchestrator.dispatchPlan and the actor
// only ever reads the pending-info queue and spawns sibling actors. This is the
// structural guarantee behind REQ-115-05.
type goalActor struct {
	oc        orchestrateConfig
	goalMu    sync.Mutex
	goal      supervisor.Task
	mailbox   chan supervisor.Message
	mailboxes *commandMailboxes
	admit     chan struct{}
	wg        *sync.WaitGroup
	// shutdown is the control-loop's drain-only stop signal (closed when the source is
	// exhausted). It stops an AwaitingApproval actor's command-drain loop; it does NOT
	// interrupt an in-flight dispatch (the held worker finishes as-is - task 116 owns
	// teardown).
	shutdown <-chan struct{}

	admitMu          sync.Mutex
	initialAdmitHeld bool
	manageAdmit      bool

	beginDone  <-chan struct{}
	handleDone <-chan struct{}

	// amendSeq is the monotonic amendment counter for THIS goal. Each MsgInfo on an
	// already-dispatched goal increments it to derive a collision-free `G/amend-N`
	// ID (TC-115-04/06: amend-1, amend-2, ...). It is touched only by the single
	// command-drain goroutine, so a plain int is race-free; atomic is used for
	// defensiveness and to make the read in a test trivially safe.
	amendSeq atomic.Int64
}

// snapshotGoal returns a value copy of the actor's current goal under goalMu.
func (a *goalActor) snapshotGoal() supervisor.Task {
	a.goalMu.Lock()
	defer a.goalMu.Unlock()
	return a.goal
}

// goalID returns the actor's goal ID under goalMu.
func (a *goalActor) goalID() string {
	a.goalMu.Lock()
	defer a.goalMu.Unlock()
	return a.goal.ID
}

// foldInfo folds additional operator info lines into the actor's goal spec under
// goalMu and returns the updated Task value.
func (a *goalActor) foldInfo(info []string) supervisor.Task {
	a.goalMu.Lock()
	defer a.goalMu.Unlock()
	a.goal.Spec = orchestrator.FoldGoalText(a.goal.Spec, info)
	return a.goal
}

// releaseInitialAdmit releases the initial active-compute admission slot acquired
// by runGoalActor (if still held) so a parked actor awaiting human input never
// blocks MAX_GOALS intake. Safe to call multiple times and across goroutines.
func (a *goalActor) releaseInitialAdmit() {
	a.admitMu.Lock()
	held := a.initialAdmitHeld
	a.initialAdmitHeld = false
	a.admitMu.Unlock()
	if held && a.admit != nil {
		<-a.admit
	}
}

// reacquireInitialAdmit re-acquires an admission slot before active planning/dispatch
// resumes after an interactive pause, honoring context cancellation.
func (a *goalActor) reacquireInitialAdmit(ctx context.Context) bool {
	if !a.manageAdmit || a.admit == nil {
		return true
	}
	select {
	case a.admit <- struct{}{}:
		a.admitMu.Lock()
		a.initialAdmitHeld = true
		a.admitMu.Unlock()
		return true
	case <-ctx.Done():
		return false
	}
}

// runGoalActor is the goal-actor entry the control loop spawns per new-goal. It
// acquires the goal-admission slot, then runs Handle while concurrently draining
// the mailbox so an info/cancel that arrives during the goal's life is processed at
// a checkpoint without blocking - or mutating - the in-flight dispatch.
//
// Ordering (ADR 054 §6 race surface (b)): the mailbox and registry entry already
// exist (routeNewGoal created them before spawning this actor), so an info that
// arrives at actor startup is delivered, not lost.
func (oc orchestrateConfig) runGoalActor(ctx context.Context, goal supervisor.Task, mailboxes *commandMailboxes, admit chan struct{}, wg *sync.WaitGroup, shutdown <-chan struct{}) {
	wg.Add(1)
	go func() {
		defer wg.Done()

		// Acquire a goal-admission slot. While the fleet is at maxGoals live goals this
		// blocks - the goal stays Queued in the registry (Handle has not run). When a
		// slot frees, the actor proceeds.
		// NOTE: shutdown is intentionally NOT a case here. An actor that has been spawned
		// (including an amendment spawned after the source was exhausted) is in-flight
		// work that must run to completion - the shutdown signal only stops a lingering
		// AwaitingApproval drain loop (drainPostHandle), it never abandons pending work.
		select {
		case admit <- struct{}{}:
		case <-ctx.Done():
			oc.registry.SetState(goal.ID, orchestrator.StateFailed)
			return
		}

		mailbox, _ := mailboxes.Lookup(goal.ID)
		a := &goalActor{
			oc:               oc,
			goal:             goal,
			mailbox:          mailbox,
			mailboxes:        mailboxes,
			admit:            admit,
			wg:               wg,
			shutdown:         shutdown,
			initialAdmitHeld: true,
			manageAdmit:      true,
		}
		defer a.releaseInitialAdmit()
		a.run(ctx)
	}()
}

// run drives BeginGoal (and then ConfirmAndPlan if not auto-intake or completed clarification)
// while a sibling goroutine drains the command mailbox at checkpoint boundaries
// (apply-info-at-checkpoint).
func (a *goalActor) run(ctx context.Context) {
	beginDone := make(chan struct{})
	handleDone := make(chan struct{})
	confirmChan := make(chan struct{})
	a.beginDone = beginDone
	a.handleDone = handleDone

	var drainWG sync.WaitGroup
	if a.mailbox != nil {
		drainWG.Add(1)
		go func() {
			defer drainWG.Done()
			a.drainCommands(ctx, handleDone, confirmChan)
		}()
	}

	initGoal := a.snapshotGoal()
	gid := initGoal.ID

	// BeginGoal initiates the goal. If AGENT_BUILDER_INTAKE=auto, it plans/dispatches directly.
	if err := a.oc.orch.BeginGoal(ctx, initGoal); err != nil {
		_ = err // registry state will be set to StateFailed inside BeginGoal
	}
	st, ok := a.oc.registry.Get(gid)
	clarifying := ok && st.State == orchestrator.StateClarifying
	close(beginDone)

	// Check if the goal was paused in StateClarifying
	if clarifying {
		a.releaseInitialAdmit()
		select {
		case <-confirmChan:
			if !a.reacquireInitialAdmit(ctx) {
				a.oc.registry.SetState(gid, orchestrator.StateFailed)
				close(handleDone)
				drainWG.Wait()
				return
			}
			// Proceed to planning/dispatching on the augmented goal.
			if _, err := a.oc.orch.ConfirmAndPlan(ctx, a.snapshotGoal()); err != nil {
				_ = err
			}
		case <-ctx.Done():
			// Cancelled
		}
	}

	// Multi-turn answer (ADR 060 §6): a KindAnswer goal answered and is now in
	// StateConversing. Linger for follow-up questions - each `info` is routed to
	// ContinueAnswer by drainCommands/applyInfo below - until cancellation or source
	// EOF, then end the conversation (StateDone). Selecting on both ctx.Done() and
	// a.shutdown means a FINITE MessageSource (env spec + EOF stdin) unblocks this
	// linger on drain even though the control loop never cancels ctx (task 147) - a
	// live/interactive source leaves shutdown open, so only cancellation ends it.
	if st, ok := a.oc.registry.Get(gid); ok && st.State == orchestrator.StateConversing {
		a.releaseInitialAdmit()
		select {
		case <-ctx.Done():
		case <-a.shutdown:
		}
		a.oc.orch.EndConversation(gid)
	}

	// Release the active-compute admission slot before entering any post-handle
	// approval linger so parked approvals never block MAX_GOALS intake (task 189).
	a.releaseInitialAdmit()
	close(handleDone)
	drainWG.Wait()
}

// drainCommands reads the goal's mailbox and processes each command at a checkpoint.
// While Handle is still running (before handleDone) it blocks on the mailbox. Once
// Handle returns, it inspects the goal's lifecycle: if the goal has a pending plan
// or sub-goal approval it keeps draining until resolved, cancelled, or shutdown.
func (a *goalActor) drainCommands(ctx context.Context, handleDone <-chan struct{}, confirmChan chan struct{}) {
	for {
		select {
		case msg := <-a.mailbox:
			a.handleCommand(ctx, msg, confirmChan)
		case <-handleDone:
			a.drainPostHandle(ctx)
			return
		case <-ctx.Done():
			return
		}
	}
}

func (a *goalActor) hasPendingApproval() bool {
	if a.oc.orch == nil {
		return false
	}
	gid := a.goalID()
	return a.oc.orch.HasPendingPlan(gid) || a.oc.orch.HasPendingSubGoalApproval(gid)
}

func approvalSweepInterval(timeout time.Duration) time.Duration {
	interval := timeout / 2
	if interval < 5*time.Millisecond {
		interval = 5 * time.Millisecond
	}
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	return interval
}

// drainPostHandle runs after Handle has returned. While either a plan-level or
// sub-goal-level approval is pending, it keeps the drain loop alive (folding info,
// re-soliciting, processing approve/deny, and periodically sweeping overdue
// approval timeouts) until resolved, cancelled, or shutdown.
func (a *goalActor) drainPostHandle(ctx context.Context) {
	if !a.hasPendingApproval() {
		// Terminal goal: one non-blocking sweep of anything still buffered.
		a.sweep(ctx)
		return
	}

	var tickerCh <-chan time.Time
	if a.oc.approvalTimeout > 0 && a.oc.orch != nil {
		ticker := time.NewTicker(approvalSweepInterval(a.oc.approvalTimeout))
		defer ticker.Stop()
		tickerCh = ticker.C
	}

	for a.hasPendingApproval() {
		select {
		case msg := <-a.mailbox:
			a.handleCommand(ctx, msg, nil)
		case <-tickerCh:
			a.oc.orch.SweepApprovalTimeouts(ctx, time.Now().UTC(), a.oc.approvalTimeout)
		case <-ctx.Done():
			a.sweep(ctx)
			return
		case <-a.shutdown:
			a.sweep(ctx)
			return
		}
	}
	a.sweep(ctx)
}

// sweep applies every command currently buffered in the mailbox, non-blocking. It is
// the final pass that guarantees an info or approval delivered just before the actor
// stops (terminal goal, shutdown, or context cancellation) is still processed.
func (a *goalActor) sweep(ctx context.Context) {
	for {
		select {
		case msg := <-a.mailbox:
			a.handleCommand(ctx, msg, nil)
		default:
			return
		}
	}
}

// handleCommand dispatches one mailbox command. MsgInfo applies
// apply-info-at-checkpoint (task 115); MsgCancel tears down the goal's in-flight
// workers (task 116); MsgConfirm advances StateClarifying; MsgApprove/MsgDeny resolve
// plan-level (empty TaskID) or sub-goal-level (non-empty TaskID) approval gates.
func (a *goalActor) handleCommand(ctx context.Context, msg supervisor.Message, confirmChan chan struct{}) {
	switch msg.Kind {
	case supervisor.MsgInfo:
		a.applyInfo(ctx, msg.Text)
	case supervisor.MsgCancel:
		a.applyCancel(ctx)
	case supervisor.MsgConfirm:
		a.applyConfirm(ctx, confirmChan)
	case supervisor.MsgApprove:
		a.applyApproval(ctx, msg.TaskID, true)
	case supervisor.MsgDeny:
		a.applyApproval(ctx, msg.TaskID, false)
	}

	// On-check approval-timeout sweep (ADR 065, task 171): every processed command
	// is an opportunity to escalate any pending approval that has now waited past
	// AGENT_BUILDER_APPROVAL_TIMEOUT.
	if a.oc.approvalTimeout > 0 && a.oc.orch != nil {
		a.oc.orch.SweepApprovalTimeouts(ctx, time.Now().UTC(), a.oc.approvalTimeout)
	}
}

func (a *goalActor) waitBeginSettled(ctx context.Context) {
	if a.beginDone == nil {
		return
	}
	select {
	case <-a.beginDone:
	case <-ctx.Done():
	}
}

func (a *goalActor) waitHandleSettled(ctx context.Context) {
	if a.handleDone == nil {
		return
	}
	select {
	case <-a.handleDone:
	case <-ctx.Done():
	}
}

// applyApproval resolves either a plan-level AwaitingApproval pause (taskID == "")
// via Orchestrator.ResumeWithFold, or a sub-goal require_approval pause (taskID != "")
// via Orchestrator.ResumeApproval (ADR 065, ADR 067, tasks 171 and 189).
func (a *goalActor) applyApproval(ctx context.Context, taskID string, approved bool) {
	gid := a.goalID()
	a.waitHandleSettled(ctx)

	a.releaseInitialAdmit()
	if a.manageAdmit && a.admit != nil {
		select {
		case a.admit <- struct{}{}:
			defer func() { <-a.admit }()
		case <-ctx.Done():
			return
		}
	}

	verb := "approve"
	if !approved {
		verb = "deny"
	}

	if taskID == "" {
		pendingInfo := a.oc.registry.PendingInfo(gid)
		currentGoal := a.snapshotGoal()
		res, err := a.oc.orch.ResumeWithFold(ctx, orchestrator.Approval{
			From:     "operator",
			To:       "orchestrator",
			GoalID:   gid,
			Approved: approved,
		}, currentGoal)
		if err != nil {
			a.oc.report(ctx, fmt.Sprintf("%s for goal %q failed: %v", verb, gid, err))
			return
		}
		if approved && len(pendingInfo) > 0 {
			currentGoal = a.foldInfo(pendingInfo)
		}
		if approved && a.oc.goalMaxAttempts > 1 && !res.HasPendingApproval() && res.HasTerminalFailure() && ctx.Err() == nil {
			if _, rerr := a.oc.orch.ContinueAfterResumeFailure(ctx, currentGoal, res, a.oc.goalMaxAttempts); rerr != nil {
				_ = rerr
			}
		}
		return
	}

	if err := a.oc.orch.ResumeApproval(ctx, gid, taskID, approved); err != nil {
		a.oc.report(ctx, fmt.Sprintf("%s for goal %q task %q failed: %v", verb, gid, taskID, err))
	}
}

func (a *goalActor) applyConfirm(ctx context.Context, confirmChan chan struct{}) {
	a.waitBeginSettled(ctx)
	gid := a.goalID()
	st, ok := a.oc.registry.Get(gid)
	if ok && st.State == orchestrator.StateClarifying {
		if confirmChan != nil {
			a.oc.registry.SetState(gid, orchestrator.StatePlanning)
			select {
			case <-confirmChan:
				// already closed
			default:
				close(confirmChan)
			}
		}
	} else {
		a.oc.report(ctx, fmt.Sprintf("confirm ignored: goal %q is not in clarifying state", gid))
	}
}

// applyCancel stops the goal and tears down its in-flight sub-goal workers (ADR 054
// §5, task 116). It is a SECOND trigger into the existing box.Kill/Teardown path -
// no new teardown mechanism is invented:
//
//  1. Project StateCancelled before firing the per-goal CancelFunc so a lingering
//     StateConversing actor waking from ctx.Done() into EndConversation preserves
//     StateCancelled rather than overwriting it with StateDone (REQ-191-01).
//  2. Fire the goal's CancelFunc (registry.Cancel). This cancels ONLY this goal's
//     derived ctx, which propagates through Handle -> dispatchPlan -> runtime.Run ->
//     Supervisor.Run to the run-loop's case <-ctx.Done(): arm, killing+tearing down
//     each in-flight worker box. A worker parked on the worker semaphore unblocks
//     (Acquire returns ctx.Err()); a dispatched worker's deferred Release returns its
//     permit - so the fleet-wide cap never leaks a permit on cancel (REQ-116-04). The
//     wall-clock timeout remains the independent backstop.
//  3. Consume the plan from the PlanStore under the SAME delete path Resume uses, so
//     a cancel racing a Resume-approve cannot leave a plan a late approval could
//     resurrect (REQ-116-03 / §6 race (d)). A tamper signal on delete-verify is
//     surfaced loudly (it already emitted a tamper audit event inside the store path).
//  4. Re-assert the terminal Cancelled state and report the cancellation. Partial-
//     teardown failures are NOT swallowed: each failed worker teardown surfaces as a
//     failed sub-goal outcome in the goal's PlanResult report (errors.Join'd kill/
//     cancel error in the outcome Detail), which Handle's dispatchPlan emits over the
//     Reporter - the operator sees the leak requiring attention (REQ-116-05).
func (a *goalActor) applyCancel(ctx context.Context) {
	gid := a.goalID()

	// 1. Mark Cancelled before unblocking ctx.Done() waiters (e.g. StateConversing linger).
	a.oc.registry.SetState(gid, orchestrator.StateCancelled)

	// 2. Fire the per-goal cancel context - the in-flight-worker teardown trigger.
	cancelled := a.oc.registry.Cancel(gid)

	// 3. Consume the plan under the same delete path as Resume (no double-dispatch)
	// and mark any non-terminal RunStore record terminal so restarts stay cancelled.
	if a.oc.orch != nil {
		if _, err := a.oc.orch.ConsumePlanOnCancel(gid); err != nil {
			a.oc.report(ctx, fmt.Sprintf("cancel for goal %q: plan-consume error: %v", gid, err))
		}
		a.oc.orch.CancelRecord(gid)
	}

	// 4. Terminal Cancelled projection + report. Set state regardless of whether a
	// CancelFunc was found (a goal cancelled before it registered, or already torn
	// down, is still Cancelled from the operator's view).
	a.oc.registry.SetState(gid, orchestrator.StateCancelled)
	if cancelled {
		a.oc.report(ctx, fmt.Sprintf("cancelled goal %q: tearing down in-flight workers", gid))
	} else {
		a.oc.report(ctx, fmt.Sprintf("cancelled goal %q", gid))
	}
}

// applyInfo implements apply-info-at-checkpoint for one info text (ADR 054 §4):
//
//  1. Queue, don't interrupt - append to the registry's pending-info queue. This is
//     the only synchronous write and it touches no running worker.
//  2. Fold at the next checkpoint, chosen by the goal's CURRENT lifecycle state:
//     - AwaitingApproval -> re-solicit approval (surface the queued info with the
//     solicitation); the fold re-plan happens on ResumeWithFold-approve.
//     - anything else (Planning/Dispatching/terminal) -> no upcoming natural
//     checkpoint for this info, so SPAWN an amendment sub-goal `G/amend-N` through
//     the normal gated Handle path. The running workers are untouched.
func (a *goalActor) applyInfo(ctx context.Context, text string) {
	gid := a.goalID()

	// 1. Queue-don't-interrupt: the single synchronous write.
	a.oc.registry.EnqueueInfo(gid, text)

	// 2. Choose the checkpoint by the goal's CURRENT lifecycle state.
	st, ok := a.oc.registry.Get(gid)
	state := orchestrator.StateQueued
	if ok {
		state = st.State
	}

	switch state {
	case orchestrator.StateClarifying:
		// Conversational intake pause: drain the info, fold it under goalMu, and re-clarify.
		info := a.oc.registry.DrainInfo(gid)
		folded := a.foldInfo(info)
		if err := a.oc.orch.ClarifyAndReport(ctx, folded); err != nil {
			a.oc.report(ctx, fmt.Sprintf("info for goal %q: re-clarify failed: %v", gid, err))
		}
	case orchestrator.StateConversing:
		// Multi-turn answer (ADR 060 §6): the info is a follow-up question. Drain it and
		// re-answer with the conversation transcript as context.
		followup := strings.TrimSpace(strings.Join(a.oc.registry.DrainInfo(gid), " "))
		if err := a.oc.orch.ContinueAnswer(ctx, gid, followup); err != nil {
			a.oc.report(ctx, fmt.Sprintf("info for goal %q: follow-up failed: %v", gid, err))
		}
	case orchestrator.StateAwaitingApproval:
		// Paused at the approval checkpoint: surface the queued info WITH the approval
		// solicitation (TC-115-02). The drain/fold happens on approve via
		// ResumeWithFold; we only re-solicit here (the queue is left intact for the fold).
		if err := a.oc.orch.SolicitApproval(ctx, gid); err != nil {
			a.oc.report(ctx, fmt.Sprintf("info for goal %q: re-solicit failed: %v", gid, err))
		}
	case orchestrator.StateQueued, orchestrator.StatePlanning:
		// Heading toward the approval checkpoint (admitted/planning, not yet paused or
		// dispatched). The info is queued; it will be surfaced + folded when the goal
		// reaches its AwaitingApproval checkpoint. Nothing more to do synchronously -
		// queue-don't-interrupt holds, and there is an upcoming natural checkpoint.
	default:
		// Dispatching or terminal (Done/Failed/Cancelled): the goal is PAST its approval
		// gate, so there is no upcoming natural checkpoint for this info. Drain the queue
		// and spawn an amendment sub-goal through the normal gated path. The running
		// workers are never touched (amendment is an independent sibling actor).
		a.spawnAmendment(ctx, a.oc.registry.DrainInfo(gid))
	}
}

// spawnAmendment spawns one amendment goal actor per drained info line, each with a
// monotonic, collision-free `G/amend-N` ID (TC-115-04/06). The amendment carries the
// info as its goal text and the PARENT goal's Repo, so it flows through the SAME
// Handle -> spawn-plan/spawn-worker + self-repo bright-line path as any goal - an
// info-spawned amendment cannot bypass a gate (REQ-115-06). The parent's running
// workers are never touched: the amendment is an independent sibling actor.
func (a *goalActor) spawnAmendment(ctx context.Context, infos []string) {
	parent := a.snapshotGoal()
	for _, text := range infos {
		n := a.amendSeq.Add(1)
		amendID := fmt.Sprintf("%s/amend-%d", parent.ID, n)
		amend := supervisor.Task{ID: amendID, Repo: parent.Repo, Spec: text}

		// register-then-start: mailbox + registry entry before the actor goroutine, so
		// the amendment is addressable (a future info on the amendment itself routes).
		a.mailboxes.Create(amendID)
		a.oc.registry.Register(amendID, orchestrator.StateQueued)

		// The amendment runs as its own goal actor under the SAME admission slot model.
		// It is gated end-to-end by Handle (spawn-plan + per-sub-goal spawn-worker +
		// self-repo bright line) - no bypass via the amendment route. It inherits the
		// same drain-shutdown signal so a lingering amendment actor also stops cleanly.
		a.oc.runGoalActor(ctx, amend, a.mailboxes, a.admit, a.wg, a.shutdown)
	}
}

// rehydrateStartup registers in-flight RunStore records and durable PlanStore
// pending plans inside the control plane before steady-state intake begins
// (REQ-194-03):
//   - StatusNeedsHuman: projected as StateFailed with one operator report, never
//     auto-dispatched.
//   - StatusAwaitingApproval (or non-empty Pending): mailbox, StateAwaitingApproval
//     projection, per-goal cancel handle, and a lingering approval actor awaiting
//     operator approve/deny/cancel without auto-dispatch.
//   - StatusRunning (or StatusPending with no Pending): mailbox, StateQueued
//     projection, per-goal cancel handle, and an asynchronous running actor calling
//     ResumeFromRecord without blocking intake.
func (oc orchestrateConfig) rehydrateStartup(ctx context.Context, mailboxes *commandMailboxes, admit chan struct{}, wg *sync.WaitGroup, shutdown <-chan struct{}) {
	if len(oc.rehydratedRecords) == 0 && !oc.rehydratePlans {
		return
	}

	seen := make(map[string]bool, len(oc.rehydratedRecords))
	for _, rec := range oc.rehydratedRecords {
		if rec.GoalID == "" {
			continue
		}
		seen[rec.GoalID] = true

		var plan orchestrator.Plan
		hasPlan := len(rec.Plan) > 0 && json.Unmarshal(rec.Plan, &plan) == nil
		goalSpec := rec.Goal
		if goalSpec == "" && hasPlan {
			goalSpec = plan.Goal
		}
		goalTask := supervisor.Task{ID: rec.GoalID, Spec: goalSpec}

		switch {
		case rec.Status == runstore.StatusNeedsHuman:
			oc.registry.Register(rec.GoalID, orchestrator.StateFailed)
			oc.projectRehydratedSubGoals(rec, plan, hasPlan)
			oc.report(supervisor.WithGoalID(ctx, rec.GoalID),
				fmt.Sprintf("needs-human: goal %q requires human attention (parked on startup; not re-dispatched)", rec.GoalID))

		case rec.Status == runstore.StatusAwaitingApproval || len(rec.Pending) > 0:
			if len(rec.Pending) == 0 && hasPlan && oc.orch != nil {
				if plan.GoalID == "" {
					plan.GoalID = rec.GoalID
				}
				oc.orch.RestorePendingPlan(plan)
			}
			mailbox := mailboxes.Create(rec.GoalID)
			oc.registry.Register(rec.GoalID, orchestrator.StateAwaitingApproval)
			oc.projectRehydratedSubGoals(rec, plan, hasPlan)
			goalCtx, cancel := context.WithCancel(supervisor.WithGoalID(ctx, rec.GoalID))
			oc.registry.SetCancelFunc(rec.GoalID, cancel)
			oc.runRehydratedApprovalActor(goalCtx, goalTask, mailbox, mailboxes, admit, wg, shutdown)

		default:
			mailbox := mailboxes.Create(rec.GoalID)
			oc.registry.Register(rec.GoalID, orchestrator.StateQueued)
			oc.projectRehydratedSubGoals(rec, plan, hasPlan)
			goalCtx, cancel := context.WithCancel(supervisor.WithGoalID(ctx, rec.GoalID))
			oc.registry.SetCancelFunc(rec.GoalID, cancel)
			oc.runRehydratedRunningActor(goalCtx, rec, goalTask, mailbox, mailboxes, admit, wg, shutdown)
		}
	}

	if oc.rehydratePlans && oc.orch != nil {
		for _, plan := range oc.orch.PendingPlans() {
			if plan.GoalID == "" || seen[plan.GoalID] {
				continue
			}
			seen[plan.GoalID] = true
			mailbox := mailboxes.Create(plan.GoalID)
			oc.registry.Register(plan.GoalID, orchestrator.StateAwaitingApproval)
			goalCtx, cancel := context.WithCancel(supervisor.WithGoalID(ctx, plan.GoalID))
			oc.registry.SetCancelFunc(plan.GoalID, cancel)
			goalTask := supervisor.Task{ID: plan.GoalID, Spec: plan.Goal}
			oc.runRehydratedApprovalActor(goalCtx, goalTask, mailbox, mailboxes, admit, wg, shutdown)
		}
	}
}

func (oc orchestrateConfig) projectRehydratedSubGoals(rec runstore.Record, plan orchestrator.Plan, hasPlan bool) {
	recipeByTask := make(map[string]string)
	if hasPlan {
		for _, sub := range plan.SubGoals {
			recipeByTask[sub.Task.ID] = sub.RecipeName
		}
	}
	pendingTasks := make(map[string]bool, len(rec.Pending))
	for _, p := range rec.Pending {
		pendingTasks[p.TaskID] = true
	}
	projected := make(map[string]bool, len(rec.Attempts))
	for _, att := range rec.Attempts {
		state := "running"
		switch att.Status {
		case runstore.StatusCompleted:
			state = "done"
		case runstore.StatusAwaitingApproval:
			state = "awaiting-approval"
		case runstore.StatusFailed, runstore.StatusNeedsHuman:
			state = "failed"
		}
		if pendingTasks[att.TaskID] {
			state = "awaiting-approval"
		}
		projected[att.TaskID] = true
		oc.registry.SetSubGoal(rec.GoalID, orchestrator.SubGoalProgress{
			Name:   att.TaskID,
			Recipe: recipeByTask[att.TaskID],
			State:  state,
		})
	}
	for _, p := range rec.Pending {
		if projected[p.TaskID] {
			continue
		}
		oc.registry.SetSubGoal(rec.GoalID, orchestrator.SubGoalProgress{
			Name:   p.TaskID,
			Recipe: recipeByTask[p.TaskID],
			State:  "awaiting-approval",
		})
	}
}

func (oc orchestrateConfig) runRehydratedApprovalActor(ctx context.Context, goal supervisor.Task, mailbox chan supervisor.Message, mailboxes *commandMailboxes, admit chan struct{}, wg *sync.WaitGroup, shutdown <-chan struct{}) {
	settled := make(chan struct{})
	close(settled)
	a := &goalActor{
		oc:               oc,
		goal:             goal,
		mailbox:          mailbox,
		mailboxes:        mailboxes,
		admit:            admit,
		wg:               wg,
		shutdown:         shutdown,
		initialAdmitHeld: false,
		manageAdmit:      true,
		beginDone:        settled,
		handleDone:       settled,
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.drainPostHandle(ctx)
	}()
}

func (oc orchestrateConfig) runRehydratedRunningActor(ctx context.Context, rec runstore.Record, goal supervisor.Task, mailbox chan supervisor.Message, mailboxes *commandMailboxes, admit chan struct{}, wg *sync.WaitGroup, shutdown <-chan struct{}) {
	wg.Add(1)
	go func() {
		defer wg.Done()

		select {
		case admit <- struct{}{}:
		case <-ctx.Done():
			oc.registry.SetStateIfNotCancelled(rec.GoalID, orchestrator.StateFailed)
			return
		}

		settled := make(chan struct{})
		close(settled)
		handleDone := make(chan struct{})
		a := &goalActor{
			oc:               oc,
			goal:             goal,
			mailbox:          mailbox,
			mailboxes:        mailboxes,
			admit:            admit,
			wg:               wg,
			shutdown:         shutdown,
			initialAdmitHeld: true,
			manageAdmit:      true,
			beginDone:        settled,
			handleDone:       handleDone,
		}
		defer a.releaseInitialAdmit()

		var drainWG sync.WaitGroup
		if mailbox != nil {
			drainWG.Add(1)
			go func() {
				defer drainWG.Done()
				a.drainCommands(ctx, handleDone, nil)
			}()
		}

		if oc.orch != nil {
			if _, err := oc.orch.ResumeFromRecord(ctx, rec); err != nil && ctx.Err() == nil {
				oc.registry.SetStateIfNotCancelled(rec.GoalID, orchestrator.StateFailed)
				oc.report(ctx, fmt.Sprintf("rehydrate goal %q failed: %v", rec.GoalID, err))
			}
		}

		a.releaseInitialAdmit()
		close(handleDone)
		drainWG.Wait()
	}()
}
