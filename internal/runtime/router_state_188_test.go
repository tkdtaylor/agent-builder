package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/router"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"

	_ "github.com/tkdtaylor/agent-builder/internal/recipe/generaltask"
)

func newQuotaTestCatalog188() *registry.Catalog {
	cat := registry.NewCatalog()
	cat.RegisterEntry(registry.RegistryEntry{
		ID:             "claude-quota-188",
		Harness:        registry.HarnessClaudeCLI,
		CapabilityTier: 2,
		CostWeight:     1,
		SecretRef:      "claude-secret-ref",
		Budget: registry.QuotaBudget{
			Limit:  20,
			Window: time.Hour,
		},
		Availability: registry.Availability{
			Status: registry.AvailStatusAvailable,
		},
	})
	return cat
}

// TC-188-05: Concurrent runtime.Run workers sharing one AGENT_BUILDER_ROUTER_STATE_PATH
// update quota state atomically without torn JSON reads or lost Usage increments.
func TestTC188_05_ConcurrentWorkersAccumulateRouterUsageAtomically(t *testing.T) {
	origBuildCatalog := buildCatalog
	buildCatalog = func(_ Config) (*registry.Catalog, error) {
		return newQuotaTestCatalog188(), nil
	}
	t.Cleanup(func() { buildCatalog = origBuildCatalog })

	launcherPath := filepath.Join(t.TempDir(), "fake-launcher.sh")
	if err := os.WriteFile(launcherPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake launcher: %v", err)
	}
	statePath := filepath.Join(t.TempDir(), "router-state.json")

	stopReader := make(chan struct{})
	readerErrCh := make(chan error, 1)
	go func() {
		defer close(readerErrCh)
		for {
			select {
			case <-stopReader:
				return
			default:
				r := router.New(newQuotaTestCatalog188())
				if err := r.LoadState(statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
					readerErrCh <- err
					return
				}
			}
		}
	}()

	const workers = 8
	var wg sync.WaitGroup
	errs := make([]error, workers)
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			cfg := Config{
				RecipeName:      "general-task",
				Completer:       delayedCompleter188{delay: 15 * time.Millisecond},
				ExecBoxLauncher: launcherPath,
				RunTimeout:      10 * time.Second,
				MaxAttempts:     1,
				ClaudeToken:     "tok-claude",
				RouterStatePath: statePath,
				DispatchedTask: &supervisor.Task{
					ID:   fmt.Sprintf("quota-worker-%d", idx),
					Spec: fmt.Sprintf("generate summary %d", idx),
				},
			}
			errs[idx] = Run(context.Background(), cfg, io.Discard)
		}(i)
	}
	wg.Wait()
	close(stopReader)

	if rerr := <-readerErrCh; rerr != nil {
		t.Fatalf("concurrent LoadState observed corrupted/torn JSON: %v", rerr)
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d failed: %v", i, err)
		}
	}

	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("stat %q: %v", statePath, err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("router state file permissions = %o, want 0600", got)
	}

	verifyCat := newQuotaTestCatalog188()
	verifyRouter := router.New(verifyCat)
	if err := verifyRouter.LoadState(statePath); err != nil {
		t.Fatalf("LoadState(%q): %v", statePath, err)
	}
	entry, ok := verifyCat.LookupEntry("claude-quota-188")
	if !ok {
		t.Fatal("entry claude-quota-188 missing after LoadState")
	}
	if entry.Usage != workers {
		t.Fatalf("Usage after %d concurrent workers = %d, want exact %d (no lost increments)", workers, entry.Usage, workers)
	}
	if entry.Availability.Status != registry.AvailStatusAvailable {
		t.Errorf("Availability.Status = %q, want %q (limit=20 > usage=8)", entry.Availability.Status, registry.AvailStatusAvailable)
	}
}

type artifactWritingExecutor188 struct {
	worktree string
}

func (e artifactWritingExecutor188) Run(_ context.Context, task supervisor.Task) (supervisor.Result, error) {
	p := filepath.Join(e.worktree, "result.md")
	if err := os.WriteFile(p, []byte("ok: "+task.Spec+"\n"), 0o600); err != nil {
		return supervisor.Result{}, err
	}
	return supervisor.Result{Branch: "artifact/result.md", OK: true}, nil
}

// TC-188-06: runtime.Run with an injected config.Executor and RouterStatePath
// completes cleanly without nil-pointer dereference when rtr is nil.
func TestTC188_06_RunWithInjectedExecutorAndRouterStatePathDoesNotPanic(t *testing.T) {
	launcherPath := filepath.Join(t.TempDir(), "fake-launcher.sh")
	if err := os.WriteFile(launcherPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake launcher: %v", err)
	}
	worktree := t.TempDir()
	statePath := filepath.Join(t.TempDir(), "state.json")

	cfg := Config{
		RecipeName:      "general-task",
		Worktree:        worktree,
		Executor:        artifactWritingExecutor188{worktree: worktree},
		RouterStatePath: statePath,
		ExecBoxLauncher: launcherPath,
		RunTimeout:      5 * time.Second,
		MaxAttempts:     1,
		DispatchedTask: &supervisor.Task{
			ID:   "tc-188-06",
			Spec: "injected executor with router state path",
		},
	}

	if err := Run(context.Background(), cfg, io.Discard); err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
}

// TC-188-05 (Router mutex guard): concurrent OnGateFailure, Select,
// ResetEscalation, and RecordDispatch on one Router instance are race-free.
func TestTC188_05_RouterEscalatedMutexConcurrentSafety(t *testing.T) {
	cat := newQuotaTestCatalog188()
	cat.RegisterEntry(registry.RegistryEntry{
		ID:             "local-fallback-188",
		Harness:        registry.HarnessOllamaNative,
		CapabilityTier: 2,
		CostWeight:     2,
		Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
	})
	r := router.New(cat)

	var wg sync.WaitGroup
	wg.Add(6)
	for i := 0; i < 6; i++ {
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				if id%2 == 0 {
					r.OnGateFailure("claude-quota-188")
				} else {
					r.ResetEscalation()
				}
				_, _ = r.Select(router.RoutingSpec{MinCapability: 1})
				r.RecordDispatch("claude-quota-188")
			}
		}(i)
	}
	wg.Wait()
}
