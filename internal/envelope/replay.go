package envelope

import (
	"fmt"
	"sync"
	"time"
)

// DefaultReplayCacheMaxEntries is the default upper bound on retained nonces
// in a ReplayCache constructed via NewReplayCache.
const DefaultReplayCacheMaxEntries = 65536

type nonceEntry struct {
	nonce string
	ts    time.Time
}

// ReplayCache guards against replay attacks by tracking timestamps and nonces.
// It maintains a time-freshness window and a bounded nonce set, with amortized
// eviction of nonces older than 2xWindow and deterministic FIFO eviction when
// MaxEntries is reached.
//
// IMPORTANT: The cache IS internally protected by a mutex and is safe for concurrent
// access: task 086 (N-concurrent workers) and 083 SEC-001 depend on ONE long-lived
// shared ReplayCache per direction across all concurrent workers. Do not remove the
// mutex or use per-worker caches (a virgin cache accepts a replayed envelope and
// defeats replay protection). Concurrent calls to Check/Evict are serialized by mu.
type ReplayCache struct {
	// Window is the freshness window (default 60s). Timestamps outside
	// [now-Window, now+Window] are rejected.
	Window time.Duration

	// MaxEntries is the maximum number of nonces retained simultaneously.
	MaxEntries int

	// nonces maps nonce strings to the timestamp they were recorded.
	nonces map[string]time.Time

	// order tracks insertion order for O(1) amortized head expiry and FIFO eviction.
	order         []nonceEntry
	head          int
	opsSinceSweep int

	// mu protects all fields during Check/Len/Evict.
	mu sync.Mutex
}

// NewReplayCache constructs a ReplayCache with the given window and
// DefaultReplayCacheMaxEntries capacity. The default window is 60 seconds
// if zero or negative is passed.
func NewReplayCache(window time.Duration) *ReplayCache {
	return NewReplayCacheWithMax(window, DefaultReplayCacheMaxEntries)
}

// NewReplayCacheWithMax constructs a ReplayCache with the given freshness window
// and maximum retained nonce capacity. Non-positive window defaults to 60 seconds;
// non-positive maxEntries defaults to DefaultReplayCacheMaxEntries.
func NewReplayCacheWithMax(window time.Duration, maxEntries int) *ReplayCache {
	if window <= 0 {
		window = 60 * time.Second
	}
	if maxEntries <= 0 {
		maxEntries = DefaultReplayCacheMaxEntries
	}
	return &ReplayCache{
		Window:     window,
		MaxEntries: maxEntries,
		nonces:     make(map[string]time.Time),
	}
}

func (rc *ReplayCache) ensureDefaults() {
	if rc.Window <= 0 {
		rc.Window = 60 * time.Second
	}
	if rc.MaxEntries <= 0 {
		rc.MaxEntries = DefaultReplayCacheMaxEntries
	}
	if rc.nonces == nil {
		rc.nonces = make(map[string]time.Time)
	}
}

// Check validates a nonce and timestamp against the replay cache.
// Returns nil if the nonce is fresh and within the time window;
// returns a wrapped sentinel error if:
//   - The timestamp is older than Window (ErrStaleTimestamp)
//   - The timestamp is newer than Window (ErrStaleTimestamp)
//   - The nonce has been seen before within 2xWindow (ErrReplay / ErrReplayedNonce)
//
// On success, the nonce is recorded in the cache, bounded by MaxEntries and 2xWindow.
func (rc *ReplayCache) Check(nonce string, ts time.Time) error {
	rc.mu.Lock()
	defer rc.mu.Unlock()

	rc.ensureDefaults()
	now := time.Now().UTC()

	// Check freshness: timestamp must be within [now-Window, now+Window].
	if ts.Before(now.Add(-rc.Window)) || ts.After(now.Add(rc.Window)) {
		return fmt.Errorf("timestamp outside freshness window: %w", ErrStaleTimestamp)
	}

	// Fast O(1) amortized eviction from the front of the FIFO queue.
	rc.evictExpiredHead(now)

	// Check for replay: nonce must not be active within the 2xWindow horizon.
	if seenTS, seen := rc.nonces[nonce]; seen {
		horizon := now.Add(-2 * rc.Window)
		if !seenTS.Before(horizon) {
			return fmt.Errorf("nonce has been seen before: %w", ErrReplay)
		}
		delete(rc.nonces, nonce)
	}

	// Amortized sweep to reclaim any out-of-order expired entries in O(1) amortized cost.
	rc.opsSinceSweep++
	sweepThreshold := len(rc.nonces)
	if sweepThreshold < 64 {
		sweepThreshold = 64
	}
	if rc.opsSinceSweep >= sweepThreshold {
		rc.evictAll(now)
	}

	// Enforce MaxEntries cap deterministically via FIFO eviction of oldest entries.
	for len(rc.nonces) >= rc.MaxEntries {
		if !rc.popOldestLive() {
			for k := range rc.nonces {
				delete(rc.nonces, k)
				break
			}
		}
	}

	// Record the new nonce.
	rc.nonces[nonce] = ts
	rc.order = append(rc.order, nonceEntry{nonce: nonce, ts: ts})
	rc.maybeCompactOrder()

	return nil
}

// Len returns the current size of the nonce set. Useful for testing.
func (rc *ReplayCache) Len() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return len(rc.nonces)
}

func (rc *ReplayCache) evictExpiredHead(now time.Time) {
	horizon := now.Add(-2 * rc.Window)
	for rc.head < len(rc.order) {
		front := rc.order[rc.head]
		curTS, exists := rc.nonces[front.nonce]
		if !exists || !curTS.Equal(front.ts) {
			rc.order[rc.head] = nonceEntry{}
			rc.head++
			continue
		}
		if curTS.Before(horizon) {
			delete(rc.nonces, front.nonce)
			rc.order[rc.head] = nonceEntry{}
			rc.head++
			continue
		}
		break
	}
}

func (rc *ReplayCache) popOldestLive() bool {
	for rc.head < len(rc.order) {
		front := rc.order[rc.head]
		rc.order[rc.head] = nonceEntry{}
		rc.head++
		curTS, exists := rc.nonces[front.nonce]
		if !exists || !curTS.Equal(front.ts) {
			continue
		}
		delete(rc.nonces, front.nonce)
		return true
	}
	return false
}

func (rc *ReplayCache) maybeCompactOrder() {
	minCompact := 64
	if rc.MaxEntries > 0 && rc.MaxEntries < minCompact {
		minCompact = rc.MaxEntries
	}
	if rc.head >= minCompact && rc.head*2 >= len(rc.order) {
		remaining := len(rc.order) - rc.head
		compacted := make([]nonceEntry, remaining)
		copy(compacted, rc.order[rc.head:])
		rc.order = compacted
		rc.head = 0
	}
}

// evictAll removes all nonces older than 2xWindow and compacts order. Must hold mu.
func (rc *ReplayCache) evictAll(now time.Time) {
	rc.ensureDefaults()
	horizon := now.Add(-2 * rc.Window)
	if rc.head < len(rc.order) {
		active := rc.order[rc.head:]
		dst := 0
		for _, entry := range active {
			curTS, exists := rc.nonces[entry.nonce]
			if !exists || !curTS.Equal(entry.ts) {
				continue
			}
			if curTS.Before(horizon) {
				delete(rc.nonces, entry.nonce)
				continue
			}
			active[dst] = entry
			dst++
		}
		for i := dst; i < len(active); i++ {
			active[i] = nonceEntry{}
		}
		rc.order = active[:dst]
	} else {
		rc.order = nil
	}
	rc.head = 0
	rc.opsSinceSweep = 0

	for nonce, ts := range rc.nonces {
		if ts.Before(horizon) {
			delete(rc.nonces, nonce)
		}
	}
}

// Evict explicitly triggers eviction of expired nonces. Useful for testing.
func (rc *ReplayCache) Evict() {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.evictAll(time.Now().UTC())
}
