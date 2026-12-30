package cli

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/orchestrator"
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
		defer func() { <-admit }()

		mailbox, _ := mailboxes.Lookup(goal.ID)
		a := &goalActor{
			oc:        oc,
			goal:      goal,
			mailbox:   mailbox,
			mailboxes: mailboxes,
			admit:     admit,
			wg:        wg,
			shutdown:  shutdown,
		}
		a.run(ctx)
	}()
}

// run drives BeginGoal (and then ConfirmAndPlan if not auto-intake or completed clarification)
// while a sibling goroutine drains the command mailbox at checkpoint boundaries
// (apply-info-at-checkpoint).
func (a *goalActor) run(ctx context.Context) {
	handleDone := make(chan struct{})
	confirmChan := make(chan struct{})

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

	// Check if the goal was paused in StateClarifying
	st, ok := a.oc.registry.Get(gid)
	if ok && st.State == orchestrator.StateClarifying {
		select {
		case <-confirmChan:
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
		select {
		case <-ctx.Done():
		case <-a.shutdown:
		}
		a.oc.orch.EndConversation(gid)
	}

	close(handleDone)
	drainWG.Wait()
}

// drainCommands reads the goal's mailbox and processes each command at a checkpoint.
// While Handle is still running (before handleDone) it blocks on the mailbox. Once
// Handle returns, it inspects the goal's lifecycle: if the goal is AwaitingApproval
// (a pending plan held in the store) it keeps draining until the context is
// cancelled or a cancel lands; otherwise it makes a final non-blocking sweep and
// returns (the goal is terminal — no further checkpoint).
func (a *goalActor) drainCommands(ctx context.Context, handleDone <-chan struct{}, confirmChan chan struct{}) {
	// While Handle is still running the actor keeps draining regardless of shutdown:
	// a goal actively planning/dispatching has in-flight work, and an info arriving
	// now must still be queued/amended (shutdown only stops a POST-handle lingering
	// AwaitingApproval drain — see drainPostHandle).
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

// drainPostHandle runs after Handle has returned. If the goal is AwaitingApproval it
// keeps the drain loop alive (folding info, re-soliciting) until the context is
// cancelled — so an info that arrives while the goal is paused at the approval
// checkpoint is still applied. Otherwise (the goal dispatched or failed — no further
// checkpoint) it makes a single non-blocking sweep so an info buffered just before
// Handle returned is still folded as an amendment, then returns.
func (a *goalActor) drainPostHandle(ctx context.Context) {
	if a.oc.orch.HasPendingPlan(a.goalID()) {
		// AwaitingApproval: keep draining until shutdown / cancellation. The
		// fold-on-approve itself is driven by an approval message (L6/operator); here
		// the actor surfaces each arriving info with the solicitation and queues it for
		// the eventual fold. On shutdown / cancellation, a final non-blocking sweep
		// applies anything still buffered before exit so an info delivered just before
		// shutdown is not dropped.
		for {
			select {
			case msg := <-a.mailbox:
				a.handleCommand(ctx, msg, nil)
			case <-ctx.Done():
				a.sweep(ctx)
				return
			case <-a.shutdown:
				a.sweep(ctx)
				return
			}
		}
	}
	// Terminal goal: one non-blocking sweep of anything still buffered.
	a.sweep(ctx)
}

// sweep applies every command currently buffered in the mailbox, non-blocking. It is
// the final pass that guarantees an info delivered just before the actor stops
// (terminal goal, shutdown, or context cancellation) is still folded rather than
// dropped.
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
// workers (task 116). An unknown kind is ignored (the router already rejected
// malformed input upstream).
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
	// AGENT_BUILDER_APPROVAL_TIMEOUT. Reusing the command-drain path (rather than a
	// new poll loop) keeps the sweep on the existing single control goroutine. A zero
	// timeout (unset in a direct-constructed test config) or nil orchestrator skips it.
	if a.oc.approvalTimeout > 0 && a.oc.orch != nil {
		a.oc.orch.SweepApprovalTimeouts(ctx, time.Now().UTC(), a.oc.approvalTimeout)
	}
}

// applyApproval resolves a paused sub-goal by routing the operator's approve/deny
// decision to Orchestrator.ResumeApproval (ADR 065, task 171), mirroring
// applyConfirm's wiring shape. A ResumeApproval error is reported, not fatal.
func (a *goalActor) applyApproval(ctx context.Context, taskID string, approved bool) {
	gid := a.goalID()
	if err := a.oc.orch.ResumeApproval(ctx, gid, taskID, approved); err != nil {
		verb := "approve"
		if !approved {
			verb = "deny"
		}
		a.oc.report(ctx, fmt.Sprintf("%s for goal %q task %q failed: %v", verb, gid, taskID, err))
	}
}

func (a *goalActor) applyConfirm(ctx context.Context, confirmChan chan struct{}) {
	gid := a.goalID()
	st, ok := a.oc.registry.Get(gid)
	if ok && st.State == orchestrator.StateClarifying {
		if confirmChan != nil {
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

	// 3. Consume the plan under the same delete path as Resume (no double-dispatch).
	if _, err := a.oc.orch.ConsumePlanOnCancel(gid); err != nil {
		a.oc.report(ctx, fmt.Sprintf("cancel for goal %q: plan-consume error: %v", gid, err))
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
