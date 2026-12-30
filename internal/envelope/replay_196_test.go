package envelope

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestTC196_01_ReplayCacheBoundsMemoryUnderBurstTraffic tests TC-196-01:
// ReplayCache enforces a bounded max capacity under burst traffic while
// rejecting replays of retained nonces with ErrReplayedNonce / ErrReplay.
func TestTC196_01_ReplayCacheBoundsMemoryUnderBurstTraffic(t *testing.T) {
	defaultCache := NewReplayCache(time.Minute)
	if defaultCache.MaxEntries != DefaultReplayCacheMaxEntries {
		t.Fatalf("TC-196-01 default MaxEntries = %d, want %d", defaultCache.MaxEntries, DefaultReplayCacheMaxEntries)
	}

	const capLimit = 1024
	const totalInserts = 5000

	cache := NewReplayCacheWithMax(time.Minute, capLimit)
	now := time.Now().UTC()

	for i := 0; i < totalInserts; i++ {
		nonce := fmt.Sprintf("burst-nonce-%05d", i)
		if err := cache.Check(nonce, now); err != nil {
			t.Fatalf("TC-196-01 fresh nonce %d rejected unexpectedly: %v", i, err)
		}
		if got := cache.Len(); got > capLimit {
			t.Fatalf("TC-196-01 cache length %d exceeded cap %d at insert %d", got, capLimit, i)
		}
	}

	if got := cache.Len(); got != capLimit {
		t.Fatalf("TC-196-01 final cache length = %d, want %d", got, capLimit)
	}
	if len(cache.order) > 2*capLimit {
		t.Fatalf("TC-196-01 internal order slice length = %d, want <= %d", len(cache.order), 2*capLimit)
	}

	// Recent nonces within the retained FIFO window must reject replay.
	for i := totalInserts - capLimit; i < totalInserts; i++ {
		nonce := fmt.Sprintf("burst-nonce-%05d", i)
		err := cache.Check(nonce, now)
		if err == nil {
			t.Fatalf("TC-196-01 replay of retained nonce %d succeeded, want ErrReplayedNonce", i)
		}
		if !errors.Is(err, ErrReplayedNonce) || !errors.Is(err, ErrReplay) {
			t.Fatalf("TC-196-01 replay error = %v, want ErrReplayedNonce/ErrReplay", err)
		}
	}

	// Concurrent burst traffic under -race must also stay strictly within cap.
	concCache := NewReplayCacheWithMax(time.Minute, 256)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			ts := time.Now().UTC()
			for j := 0; j < 400; j++ {
				n := fmt.Sprintf("w%d-n%d", workerID, j)
				_ = concCache.Check(n, ts)
			}
		}(g)
	}
	wg.Wait()
	if got := concCache.Len(); got > 256 {
		t.Fatalf("TC-196-01 concurrent cache length = %d, want <= 256", got)
	}
}

// TestTC196_07_EnvelopeLeafIsolation tests TC-196-07:
// F-007 programmatic verification that internal/envelope remains a pure leaf
// absent from internal/supervisor.
func TestTC196_07_EnvelopeLeafIsolation(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go binary not on PATH; verified by make fitness-envelope-isolation")
	}

	out, err := exec.Command("go", "list", "-deps", "github.com/tkdtaylor/agent-builder/internal/envelope/...").Output()
	if err != nil {
		t.Skipf("go list failed (%v); verified by make fitness-envelope-isolation", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		pkg := strings.TrimSpace(line)
		if strings.Contains(pkg, "github.com/tkdtaylor/agent-builder/internal/") &&
			!strings.Contains(pkg, "agent-builder/internal/envelope") {
			t.Fatalf("TC-196-07 F-007 violated: internal/envelope imports forbidden internal package %q", pkg)
		}
	}

	supOut, err := exec.Command("go", "list", "-deps", "github.com/tkdtaylor/agent-builder/internal/supervisor/...").Output()
	if err != nil {
		t.Skipf("go list supervisor failed (%v); verified by make fitness-envelope-isolation", err)
	}
	if strings.Contains(string(supOut), "github.com/tkdtaylor/agent-builder/internal/envelope") {
		t.Fatal("TC-196-07 F-007 violated: internal/envelope appears in internal/supervisor dependency graph")
	}
}
