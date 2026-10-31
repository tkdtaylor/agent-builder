package orchestrator

import (
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// TC-183-04: HeuristicClarifier skips repository question on general-task: goals.
func TestTC183_04_HeuristicClarifierSkipsRepoQuestionOnGeneralTask(t *testing.T) {
	clarifier := NewHeuristicClarifier()

	t.Run("general-task prefix with sufficient detail is ready without repo question", func(t *testing.T) {
		task := supervisor.Task{
			ID:   "g1",
			Spec: "general-task: summarize the quarterly security metrics",
		}
		c, err := clarifier.Clarify(task)
		if err != nil {
			t.Fatalf("Clarify() unexpected error: %v", err)
		}
		if !c.Ready {
			t.Errorf("c.Ready = false, want true; questions: %v", c.Questions)
		}
		if len(c.Questions) != 0 {
			t.Errorf("len(c.Questions) = %d, want 0; got: %v", len(c.Questions), c.Questions)
		}
	})

	t.Run("general-task case-insensitive prefix is accepted", func(t *testing.T) {
		task := supervisor.Task{
			ID:   "g2",
			Spec: "GENERAL-TASK: draft vulnerability risk assessment",
		}
		c, err := clarifier.Clarify(task)
		if err != nil {
			t.Fatalf("Clarify() unexpected error: %v", err)
		}
		if !c.Ready {
			t.Errorf("c.Ready = false, want true; questions: %v", c.Questions)
		}
		if len(c.Questions) != 0 {
			t.Errorf("len(c.Questions) = %d, want 0", len(c.Questions))
		}
	})

	t.Run("general-task with insufficient body asks for task details not repo", func(t *testing.T) {
		task := supervisor.Task{
			ID:   "g3",
			Spec: "general-task: one",
		}
		c, err := clarifier.Clarify(task)
		if err != nil {
			t.Fatalf("Clarify() unexpected error: %v", err)
		}
		if c.Ready {
			t.Errorf("c.Ready = true, want false")
		}
		if len(c.Questions) != 1 || c.Questions[0] != "What would you like me to work on?" {
			t.Errorf("Questions = %v, want [\"What would you like me to work on?\"]", c.Questions)
		}
	})

	t.Run("coding goal without repo still asks for repo", func(t *testing.T) {
		task := supervisor.Task{
			ID:   "g4",
			Spec: "implement feature retry loop",
		}
		c, err := clarifier.Clarify(task)
		if err != nil {
			t.Fatalf("Clarify() unexpected error: %v", err)
		}
		if c.Ready {
			t.Errorf("c.Ready = true, want false")
		}
		if len(c.Questions) != 1 || c.Questions[0] != "Which repository should I work on?" {
			t.Errorf("Questions = %v, want [\"Which repository should I work on?\"]", c.Questions)
		}
	})
}
