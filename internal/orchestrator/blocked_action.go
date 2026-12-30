package orchestrator

import (
	"context"

	"github.com/tkdtaylor/agent-builder/internal/loop"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// classifyBlockedSpawn converts a non-allow spawn-worker decision for a NECESSARY
// sub-goal into a typed loop.BlockedAction (ADR 055 seam 4, REQ-121-01). It is the
// orchestrator-side producer of the blocked-action feedback: a policy denial of an
// action the plan needed is named by its denied resource (the recipe), action
// (spawn-worker), and the deny reason - a signal DISTINCT from a gate failure or an
// executor error. The returned BlockedAction grants nothing; it only describes the
// denial so the reevaluation path can replan or escalate.
func classifyBlockedSpawn(sub SubGoal, reason string) loop.BlockedAction {
	return loop.BlockedAction{
		Resource: sub.RecipeName,
		Action:   SpawnWorkerAction,
		Reason:   reason,
	}
}

// ReevaluateBlockedSpawn routes a blocked sub-goal spawn through bounded
// reevaluation and then to an independent human escalation (ADR 055 seam 4,
// REQ-121-02/03). It is the orchestrator-side consumer of the blocked-action
// feedback produced by classifyBlockedSpawn.
func (o *Orchestrator) ReevaluateBlockedSpawn(
	goal supervisor.Task,
	blocked loop.BlockedAction,
	maxReevaluations int,
	statusWriter loop.StatusWriter,
) (loop.ReevaluationOutcome, error) {
	return o.reevaluateBlockedSpawnContext(context.Background(), goal, blocked, maxReevaluations, statusWriter)
}

func (o *Orchestrator) reevaluateBlockedSpawnContext(
	ctx context.Context,
	goal supervisor.Task,
	blocked loop.BlockedAction,
	maxReevaluations int,
	statusWriter loop.StatusWriter,
) (loop.ReevaluationOutcome, error) {
	replan := func(b loop.BlockedAction) (loop.Reevaluation, error) {
		// Re-derive the plan from the ORIGINAL goal. The re-planned plan, not the
		// previous allow set, is the sole source of the next attempt's authorization.
		plan, err := o.planGoal(ctx, goal)
		if err != nil {
			return loop.Reevaluation{}, err
		}
		allowed := plan.AllowedResources()
		return loop.Reevaluation{
			AllowedResources: allowed,
			StillBlocked:     plan.authorizesResource(b.Resource),
		}, nil
	}

	pol, err := loop.NewReevaluationPolicy(maxReevaluations, replan)
	if err != nil {
		return loop.ReevaluationOutcome{}, err
	}
	return pol.ReevaluateBlocked(goal.ID, blocked, statusWriter)
}
