// Package generaltask provides the "general-task" recipe for non-coding,
// artifact-producing tasks that run within the supervisor security envelope
// without git branch commits or pull requests.
package generaltask

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tkdtaylor/agent-builder/internal/gate"
	"github.com/tkdtaylor/agent-builder/internal/recipe"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
	"github.com/tkdtaylor/agent-builder/internal/tasksource"
)

// OutputArtifactGate validates that the expected output artifact was produced
// and has non-empty trimmed contents.
type OutputArtifactGate struct {
	Worktree     string
	ArtifactName string
}

var _ supervisor.Gate = (*OutputArtifactGate)(nil)
var _ gate.Blocker = (*OutputArtifactGate)(nil)

// Blocks implements gate.Blocker.
func (g *OutputArtifactGate) Blocks() bool {
	return true
}

// ArtifactCheckResult captures the verification outcome for an output artifact.
type ArtifactCheckResult struct {
	Passed bool
	OK     bool
	Detail string
}

// Check inspects the artifact file in Worktree and confirms it is non-empty.
func (g *OutputArtifactGate) Check(ctx context.Context) ArtifactCheckResult {
	artifactName := strings.TrimSpace(g.ArtifactName)
	if artifactName == "" {
		artifactName = "result.md"
	}
	worktree := strings.TrimSpace(g.Worktree)
	if worktree == "" {
		return ArtifactCheckResult{Passed: false, OK: false, Detail: "worktree is empty"}
	}
	artifactPath := filepath.Join(worktree, artifactName)
	info, err := os.Stat(artifactPath)
	if err != nil {
		return ArtifactCheckResult{Passed: false, OK: false, Detail: fmt.Sprintf("artifact missing: %v", err)}
	}
	if !info.Mode().IsRegular() {
		return ArtifactCheckResult{Passed: false, OK: false, Detail: "artifact is not a regular file"}
	}
	data, err := os.ReadFile(artifactPath)
	if err != nil {
		return ArtifactCheckResult{Passed: false, OK: false, Detail: fmt.Sprintf("read artifact: %v", err)}
	}
	if strings.TrimSpace(string(data)) == "" {
		return ArtifactCheckResult{Passed: false, OK: false, Detail: "artifact is empty"}
	}
	return ArtifactCheckResult{Passed: true, OK: true, Detail: "artifact verified"}
}

// Verify implements supervisor.Gate.
func (g *OutputArtifactGate) Verify(repoPath string) gate.Verdict {
	gateCopy := *g
	if strings.TrimSpace(gateCopy.Worktree) == "" {
		gateCopy.Worktree = repoPath
	}
	res := gateCopy.Check(context.Background())
	return gate.Verdict{
		OK: res.Passed,
		Results: []gate.StepResult{
			{
				Name:   "output-artifact",
				OK:     res.Passed,
				Output: res.Detail,
			},
		},
	}
}

// ArtifactResultSink writes the output artifact to the configured destination
// without calling git or gh tools.
type ArtifactResultSink struct {
	Worktree   string
	OutputFile string
}

var _ supervisor.ResultSink = (*ArtifactResultSink)(nil)

// Publish implements supervisor.ResultSink. It ensures result.md is non-empty,
// writes it atomically (0600) to OutputFile when configured, and always
// carries the verified artifact content (and output path when set) in PublishResult.
func (s *ArtifactResultSink) Publish(ctx context.Context, req supervisor.PublishRequest) (supervisor.PublishResult, error) {
	worktree := strings.TrimSpace(req.Worktree)
	if worktree == "" {
		worktree = strings.TrimSpace(s.Worktree)
	}
	if worktree == "" {
		return supervisor.PublishResult{}, errors.New("artifact result sink: empty worktree")
	}
	resultFile := filepath.Join(worktree, "result.md")
	data, err := os.ReadFile(resultFile)
	if err != nil {
		return supervisor.PublishResult{}, fmt.Errorf("artifact result sink: read result.md: %w", err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return supervisor.PublishResult{}, errors.New("artifact result sink: result.md is empty")
	}

	outFile := strings.TrimSpace(s.OutputFile)
	if outFile == "" {
		outFile = strings.TrimSpace(os.Getenv("AGENT_BUILDER_OUTPUT_FILE"))
	}
	if outFile != "" {
		if err := writeArtifactAtomic(outFile, data); err != nil {
			return supervisor.PublishResult{}, err
		}
		return supervisor.PublishResult{
			Branch: req.Branch,
			PRURL:  outFile,
			PRID:   string(data),
		}, nil
	}
	return supervisor.PublishResult{
		Branch: req.Branch,
		PRID:   string(data),
	}, nil
}

func writeArtifactAtomic(outFile string, data []byte) error {
	dir := filepath.Dir(outFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("artifact result sink: create output dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".artifact-*.tmp")
	if err != nil {
		return fmt.Errorf("artifact result sink: create temp output: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanupTmp()
		return fmt.Errorf("artifact result sink: chmod temp output: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanupTmp()
		return fmt.Errorf("artifact result sink: write temp output: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanupTmp()
		return fmt.Errorf("artifact result sink: sync temp output: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("artifact result sink: close temp output: %w", err)
	}
	if err := os.Rename(tmpPath, outFile); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("artifact result sink: rename output file: %w", err)
	}
	return nil
}

// PublishTask publishes artifact results given a task and branch.
func (s *ArtifactResultSink) PublishTask(ctx context.Context, task supervisor.Task, branch string) (supervisor.PublishResult, error) {
	return s.Publish(ctx, supervisor.PublishRequest{
		Task:     task,
		Worktree: s.Worktree,
		Branch:   branch,
	})
}

type singleGoalSource struct {
	task supervisor.Task
	done bool
}

func (s *singleGoalSource) Next() (supervisor.Task, bool, error) {
	if s.done {
		return supervisor.Task{}, false, nil
	}
	s.done = true
	return s.task, true, nil
}

// markdownBodyGoalSource wraps a file-backed tasksource so Next() loads the
// selected markdown file contents into Task.Spec for tool-free single-shot
// completion.
type markdownBodyGoalSource struct {
	taskRoot string
	inner    supervisor.GoalSource
}

func (s *markdownBodyGoalSource) Next() (supervisor.Task, bool, error) {
	task, ok, err := s.inner.Next()
	if err != nil || !ok {
		return task, ok, err
	}
	relPath := filepath.FromSlash(strings.TrimSpace(task.Spec))
	if relPath == "" {
		return supervisor.Task{}, false, fmt.Errorf("general-task: empty task file path for task %q", task.ID)
	}
	rootClean := filepath.Clean(s.taskRoot)
	fullPath := filepath.Join(rootClean, relPath)
	relCheck, relErr := filepath.Rel(rootClean, fullPath)
	if relErr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return supervisor.Task{}, false, fmt.Errorf("general-task: task file path %q escapes task root", task.Spec)
	}
	body, readErr := os.ReadFile(fullPath)
	if readErr != nil {
		return supervisor.Task{}, false, fmt.Errorf("general-task: read task file %q: %w", task.Spec, readErr)
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return supervisor.Task{}, false, fmt.Errorf("general-task: task file %q is empty", task.Spec)
	}
	task.Spec = trimmed
	return task, true, nil
}

func newGeneralTaskRecipe() (recipe.Recipe, error) {
	goalSourceFactory := func(cfg recipe.SeamConfig) (supervisor.GoalSource, error) {
		spec := ""
		if cfg != nil {
			spec = strings.TrimSpace(cfg.GoalSpec())
		}
		if spec == "" {
			spec = strings.TrimSpace(os.Getenv("AGENT_BUILDER_GOAL_SPEC"))
		}
		if spec != "" {
			return &singleGoalSource{task: supervisor.Task{ID: "general-task-1", Spec: spec}}, nil
		}
		if cfg != nil {
			if taskRoot := strings.TrimSpace(cfg.TaskRoot()); taskRoot != "" {
				return &markdownBodyGoalSource{
					taskRoot: taskRoot,
					inner:    tasksource.NewMarkdownSource(taskRoot),
				}, nil
			}
		}
		return nil, errors.New("general-task: neither goal spec nor task root provided")
	}

	gateFactory := func() supervisor.Gate {
		return &OutputArtifactGate{ArtifactName: "result.md"}
	}

	resultSinkFactory := func(cfg recipe.SeamConfig) (supervisor.ResultSink, error) {
		out := ""
		worktree := ""
		if cfg != nil {
			out = strings.TrimSpace(cfg.OutputFile())
			worktree = cfg.Worktree()
		}
		if out == "" {
			out = strings.TrimSpace(os.Getenv("AGENT_BUILDER_OUTPUT_FILE"))
		}
		return &ArtifactResultSink{
			Worktree:   worktree,
			OutputFile: out,
		}, nil
	}

	return recipe.New(
		goalSourceFactory,
		recipe.RoutingSpec{MinCapability: 1, SensitivityHint: recipe.SensitivityNone},
		gateFactory,
		resultSinkFactory,
		map[string]interface{}{"executor_mode": "completer"},
	), nil
}

func init() {
	recipe.Register("general-task", newGeneralTaskRecipe)
}
