package audit_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/audit"
)

// TC-188-04: BlockSink preserves PolicyDecision, PolicyReason, Reason, and
// TamperDetected detail fields in emitted audit-trail CLI arguments.
func TestTC188_04_BlockSinkPreservesPolicyAndTamperDetails(t *testing.T) {
	r := newRecordingRunner()
	sink := audit.NewBlockSinkWithRunner("/tmp/audit-188.log", r)

	policyEv := audit.AuditEvent{
		Action: audit.ActionPolicyDecision,
		RunID:  "run-188",
		TaskID: "task-188",
		Detail: audit.EventDetail{
			PolicyDecision: "deny",
			PolicyReason:   "egress host blocked",
			Reason:         "policy_transport_error",
		},
	}
	if err := sink.Append(policyEv); err != nil {
		t.Fatalf("Append(policy-decision) failed: %v", err)
	}

	spawnEv := audit.AuditEvent{
		Action: audit.ActionSpawnDecided,
		RunID:  "goal-188",
		TaskID: "goal-188-0",
		Detail: audit.EventDetail{
			PolicyDecision: "require_approval",
			Reason:         "worker spawn requires approval",
		},
	}
	if err := sink.Append(spawnEv); err != nil {
		t.Fatalf("Append(spawn-decided) failed: %v", err)
	}

	tamperEv := audit.AuditEvent{
		Action: audit.ActionTamper,
		RunID:  "goal-188",
		TaskID: "goal-188",
		Detail: audit.EventDetail{
			TamperDetected: true,
			Reason:         "residue_detected",
		},
	}
	if err := sink.Append(tamperEv); err != nil {
		t.Fatalf("Append(tamper) failed: %v", err)
	}

	if len(r.calls) != 3 {
		t.Fatalf("recorded calls = %d, want 3", len(r.calls))
	}

	// 1. ActionPolicyDecision args
	polArgs := r.calls[0]
	if got := findArg(polArgs, "-decision"); got != "deny" {
		t.Errorf("policy-decision -decision = %q, want %q", got, "deny")
	}
	polTarget := findArg(polArgs, "-target")
	if !strings.Contains(polTarget, "policy_reason=egress host blocked") {
		t.Errorf("policy-decision -target = %q, missing policy_reason", polTarget)
	}
	if !strings.Contains(polTarget, "reason=policy_transport_error") {
		t.Errorf("policy-decision -target = %q, missing reason", polTarget)
	}

	// 2. ActionSpawnDecided args
	spawnArgs := r.calls[1]
	if got := findArg(spawnArgs, "-decision"); got != "require_approval" {
		t.Errorf("spawn-decided -decision = %q, want %q", got, "require_approval")
	}
	spawnTarget := findArg(spawnArgs, "-target")
	if !strings.Contains(spawnTarget, "reason=worker spawn requires approval") {
		t.Errorf("spawn-decided -target = %q, missing reason", spawnTarget)
	}

	// 3. ActionTamper args
	tamperArgs := r.calls[2]
	if got := findArg(tamperArgs, "-decision"); got != "tamper_detected" {
		t.Errorf("tamper -decision = %q, want %q", got, "tamper_detected")
	}
	tamperTarget := findArg(tamperArgs, "-target")
	if !strings.Contains(tamperTarget, "tamper_detected=true") {
		t.Errorf("tamper -target = %q, missing tamper_detected=true", tamperTarget)
	}
	if !strings.Contains(tamperTarget, "reason=residue_detected") {
		t.Errorf("tamper -target = %q, missing reason=residue_detected", tamperTarget)
	}
}

type overlapDetectingRunner struct {
	inFlight atomic.Int32
	overlap  atomic.Bool
	seq      atomic.Int64
}

func (r *overlapDetectingRunner) Run(_ []string) ([]byte, error) {
	if r.inFlight.Add(1) > 1 {
		r.overlap.Store(true)
	}
	time.Sleep(2 * time.Millisecond)
	r.inFlight.Add(-1)
	s := r.seq.Add(1)
	return json.Marshal(map[string]any{
		"seq":  s,
		"hash": fmt.Sprintf("h-%d", s),
	})
}

// TC-188-04: Concurrent BlockSink.Append calls serialize strictly through b.mu
// without overlapping subprocess invocations.
func TestTC188_04_BlockSinkSerializesConcurrentAppends(t *testing.T) {
	runner := &overlapDetectingRunner{}
	sink := audit.NewBlockSinkWithRunner("/tmp/concurrent-188.log", runner)

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(id int) {
			defer wg.Done()
			ev := audit.AuditEvent{
				Action: audit.ActionPick,
				RunID:  fmt.Sprintf("run-%d", id),
				TaskID: fmt.Sprintf("task-%d", id),
			}
			if err := sink.Append(ev); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent Append failed: %v", err)
	}
	if runner.overlap.Load() {
		t.Fatal("detected overlapping audit-trail emit invocations; BlockSink did not serialize concurrent Appends")
	}
	if got := runner.seq.Load(); got != workers {
		t.Fatalf("emitted count = %d, want %d", got, workers)
	}
	if err := sink.Seal(); err != nil {
		t.Fatalf("Seal failed: %v", err)
	}
	if err := sink.Append(makeEventFor(audit.ActionPick)); !errors.Is(err, audit.ErrAfterSeal) {
		t.Fatalf("Append after Seal = %v, want ErrAfterSeal", err)
	}
}
