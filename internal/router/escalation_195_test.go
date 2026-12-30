package router

import (
	"errors"
	"testing"
	"time"
)

// TC-195-03: Router quality escalation climbs CapabilityTier rather than
// descending to a higher-cost lower-tier entry or staying at the failed tier
// when a higher tier is eligible.
func TestTC195_03_QualityEscalationClimbsCapabilityTierWithoutDescending(t *testing.T) {
	t.Run("escalates from tier 2 to tier 3 and never descends to tier 1", func(t *testing.T) {
		r := New(catalogOf(
			entry("entry-mid", 2, 1, 100, "mid-ref"),
			entry("entry-low-expensive", 1, 5, 100, "low-ref"),
			entry("entry-high", 3, 10, 100, "high-ref"),
		))

		first := mustSelect(t, r, RoutingSpec{MinCapability: 1})
		if first.ID != "entry-mid" {
			t.Fatalf("TC-195-03 initial Select = %q, want %q", first.ID, "entry-mid")
		}

		r.OnGateFailure("entry-mid")

		second := mustSelect(t, r, RoutingSpec{MinCapability: 1})
		if second.ID != "entry-high" {
			t.Fatalf("TC-195-03 escalated Select = %q (tier %d), want %q (tier 3)", second.ID, second.CapabilityTier, "entry-high")
		}

		// Once entry-high also fails, router must NOT descend to entry-low-expensive (tier 1 < maxFailedTier 3).
		r.OnGateFailure("entry-high")
		_, err := r.Select(RoutingSpec{MinCapability: 1})
		if !errors.Is(err, ErrNoEligibleExecutor) {
			t.Fatalf("TC-195-03 expected ErrNoEligibleExecutor rather than descending to tier 1, got %v", err)
		}

		// ResetEscalation clears maxFailedTier for a fresh dispatch.
		r.ResetEscalation()
		fresh := mustSelect(t, r, RoutingSpec{MinCapability: 1})
		if fresh.ID != "entry-mid" {
			t.Fatalf("TC-195-03 Select after ResetEscalation = %q, want %q", fresh.ID, "entry-mid")
		}
	})

	t.Run("prefers higher tier over cheaper same-tier sibling, falling back to same tier only when higher tier is unavailable", func(t *testing.T) {
		r := New(catalogOf(
			entry("entry-mid-a", 2, 1, 100, "mid-a-ref"),
			entry("entry-mid-b", 2, 2, 100, "mid-b-ref"),
			entry("entry-high", 3, 10, 100, "high-ref"),
		))

		first := mustSelect(t, r, RoutingSpec{MinCapability: 1})
		if first.ID != "entry-mid-a" {
			t.Fatalf("TC-195-03 initial Select = %q, want %q", first.ID, "entry-mid-a")
		}

		r.OnGateFailure("entry-mid-a")

		// Higher tier (entry-high, tier 3) is preferred over same-tier entry-mid-b (tier 2, cost 2).
		second := mustSelect(t, r, RoutingSpec{MinCapability: 1})
		if second.ID != "entry-high" {
			t.Fatalf("TC-195-03 expected higher-tier %q over same-tier sibling, got %q", "entry-high", second.ID)
		}

		// When entry-high is quota-exhausted on a fresh escalation, same-tier entry-mid-b is used as fallback.
		r.ResetEscalation()
		r.OnQuotaExhausted("entry-high", time.Now().Add(time.Hour))
		r.OnGateFailure("entry-mid-a")

		fallback := mustSelect(t, r, RoutingSpec{MinCapability: 1})
		if fallback.ID != "entry-mid-b" {
			t.Fatalf("TC-195-03 expected same-tier fallback %q when higher tier is unavailable, got %q", "entry-mid-b", fallback.ID)
		}
	})
}
