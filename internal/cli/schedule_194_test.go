package cli

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

func tc194SetClock(fc *schedFakeClock, next time.Time) {
	fc.mu.Lock()
	fc.t = next
	fc.mu.Unlock()
}

// TC-194-03: Scheduler does not retroactively fire past-time at entries on startup
// and computes DST-safe wall-clock times.
func TestTC194_03_SchedulerSkipsPastStartupAtAndHonorsDSTWallClock(t *testing.T) {
	t.Run("a_past_startup_at_skipped_future_and_next_day_fire", func(t *testing.T) {
		schedPath := writeSchedule(t, `{"entries":[{"goal":"early-03","at":"03:00"},{"goal":"evening-17","at":"17:00"}]}`)
		entries, err := ParseScheduleFile(schedPath)
		if err != nil {
			t.Fatalf("TC-194-03(a): ParseScheduleFile: %v", err)
		}

		// Construct at 16:00: 03:00 already passed today; 17:00 is upcoming today.
		fc := &schedFakeClock{t: time.Date(2026, time.June, 15, 16, 0, 0, 0, time.UTC)}
		var mu sync.Mutex
		var fired []supervisor.Task
		s := NewScheduler(entries, fc, func(tk supervisor.Task) {
			mu.Lock()
			fired = append(fired, tk)
			mu.Unlock()
		})

		// Advance to 16:01: 03:00 must NOT retroactively fire.
		tc194SetClock(fc, time.Date(2026, time.June, 15, 16, 1, 0, 0, time.UTC))
		s.checkEntries()
		mu.Lock()
		n1601 := len(fired)
		mu.Unlock()
		if n1601 != 0 {
			t.Fatalf("TC-194-03(a): at 16:01 got %d dispatches (%v), want 0 (03:00 must not fire retroactively)", n1601, fired)
		}

		// Advance to 17:00: evening-17 fires today.
		tc194SetClock(fc, time.Date(2026, time.June, 15, 17, 0, 0, 0, time.UTC))
		s.checkEntries()
		mu.Lock()
		if len(fired) != 1 || fired[0].Spec != "evening-17" {
			t.Fatalf("TC-194-03(a): at 17:00 fired = %v, want [evening-17]", fired)
		}
		mu.Unlock()

		// Advance to next day 03:00: early-03 fires tomorrow morning.
		tc194SetClock(fc, time.Date(2026, time.June, 16, 3, 0, 0, 0, time.UTC))
		s.checkEntries()
		mu.Lock()
		defer mu.Unlock()
		if len(fired) != 2 || fired[1].Spec != "early-03" {
			t.Fatalf("TC-194-03(a): next day 03:00 fired = %v, want [evening-17, early-03]", fired)
		}
	})

	t.Run("b_spring_forward_dst_wall_clock_09_00", func(t *testing.T) {
		ny, err := time.LoadLocation("America/New_York")
		if err != nil {
			t.Fatalf("TC-194-03(b): LoadLocation America/New_York: %v", err)
		}
		schedPath := writeSchedule(t, `{"entries":[{"goal":"dst-morning","at":"09:00"}]}`)
		entries, err := ParseScheduleFile(schedPath)
		if err != nil {
			t.Fatalf("TC-194-03(b): ParseScheduleFile: %v", err)
		}

		// 2026-03-08 is the US spring-forward DST date (02:00 EST -> 03:00 EDT).
		// Construct just before 00:00 on 2026-03-07 23:45 EST.
		fc := &schedFakeClock{t: time.Date(2026, time.March, 7, 23, 45, 0, 0, ny)}
		var mu sync.Mutex
		var fired []time.Time
		s := NewScheduler(entries, fc, func(supervisor.Task) {
			mu.Lock()
			fired = append(fired, fc.Now())
			mu.Unlock()
		})

		// Check at 08:00 EDT and 08:30 EDT on 2026-03-08: must NOT fire early.
		for _, hm := range [][2]int{{8, 0}, {8, 30}} {
			tc194SetClock(fc, time.Date(2026, time.March, 8, hm[0], hm[1], 0, 0, ny))
			s.checkEntries()
			mu.Lock()
			n := len(fired)
			mu.Unlock()
			if n != 0 {
				t.Fatalf("TC-194-03(b): fired early at %02d:%02d local DST wall time", hm[0], hm[1])
			}
		}

		// Advance to 09:00 EDT local wall time: MUST fire now (midnight.Add(9h) would
		// have shifted target to 10:00 EDT and missed 09:00).
		atNine := time.Date(2026, time.March, 8, 9, 0, 0, 0, ny)
		tc194SetClock(fc, atNine)
		s.checkEntries()
		mu.Lock()
		if len(fired) != 1 || !fired[0].Equal(atNine) {
			t.Fatalf("TC-194-03(b): at 09:00 local wall time fired = %v, want 1 firing at %v", fired, atNine)
		}
		mu.Unlock()

		// Advance to 10:00 EDT: must not re-fire on the same day.
		tc194SetClock(fc, time.Date(2026, time.March, 8, 10, 0, 0, 0, ny))
		s.checkEntries()
		mu.Lock()
		defer mu.Unlock()
		if len(fired) != 1 {
			t.Fatalf("TC-194-03(b): at 10:00 local wall time fired count = %d, want 1", len(fired))
		}
	})
}

// TC-194-04: Scheduler handles microsecond ticker jitter across phase-anchored
// intervals, drives dynamic timer deadlines, and emits unique monotonic task IDs.
func TestTC194_04_SchedulerHandlesTickerJitterAndEmitsUniqueTaskIDs(t *testing.T) {
	t.Run("a_microsecond_jitter_across_5_minutes_fires_all_5_times", func(t *testing.T) {
		t0 := time.Date(2026, time.June, 15, 12, 0, 0, 0, time.UTC)
		fc := &schedFakeClock{t: t0}

		var mu sync.Mutex
		var fires int
		s := NewScheduler([]ScheduleEntry{{Goal: "every-minute", Every: time.Minute}}, fc, func(supervisor.Task) {
			mu.Lock()
			fires++
			mu.Unlock()
		})

		// Simulate realistic wakeup jitter across 5 minutes:
		// Tick 1 wakes 1ms late (t0 + 1m + 1ms), and Tick 2 wakes on-phase at t0 + 2m
		// (only 59s999ms after Tick 1). Phase-anchored deadlines must fire on all 5
		// minute boundaries without dropping onto a 2-minute cadence.
		ticks := []time.Time{
			t0.Add(1*time.Minute + 1*time.Millisecond),
			t0.Add(2 * time.Minute), // 59s999ms after tick 1
			t0.Add(3*time.Minute + 750*time.Microsecond),
			t0.Add(4 * time.Minute), // 59s999.25ms after tick 3
			t0.Add(5*time.Minute + 200*time.Microsecond),
		}
		for i, tick := range ticks {
			tc194SetClock(fc, tick)
			s.checkEntries()
			mu.Lock()
			got := fires
			mu.Unlock()
			if got != i+1 {
				t.Fatalf("TC-194-04(a): after tick %d (%v), fires = %d, want %d", i+1, tick.Sub(t0), got, i+1)
			}
		}

		// Verify ParseScheduleFile rejects zero/negative every durations.
		for _, bad := range []string{`{"entries":[{"goal":"x","every":"0s"}]}`, `{"entries":[{"goal":"x","every":"-1m"}]}`} {
			if _, err := ParseScheduleFile(writeSchedule(t, bad)); err == nil {
				t.Fatalf("TC-194-04(a): expected validation error for %s, got nil", bad)
			}
		}

		// Verify Run drives dynamic sub-minute timer deadlines accurately.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dynFired := make(chan struct{}, 8)
		dyn := NewScheduler([]ScheduleEntry{{Goal: "fast", Every: 15 * time.Millisecond}}, realClock{}, func(supervisor.Task) {
			select {
			case dynFired <- struct{}{}:
			default:
			}
		})
		go dyn.Run(ctx)
		for count := 0; count < 2; count++ {
			select {
			case <-dynFired:
			case <-time.After(1 * time.Second):
				t.Fatalf("TC-194-04(a): dynamic timer did not fire tick %d within 1s", count+1)
			}
		}
		cancel()
		<-dyn.Done()
	})

	t.Run("b_same_second_firings_emit_distinct_monotonic_task_ids", func(t *testing.T) {
		t0 := time.Date(2026, time.June, 15, 12, 0, 0, 0, time.UTC)
		fc := &schedFakeClock{t: t0}

		var mu sync.Mutex
		var ids []string
		s := NewScheduler([]ScheduleEntry{{Goal: "subsecond", Every: 100 * time.Millisecond}}, fc, func(tk supervisor.Task) {
			mu.Lock()
			ids = append(ids, tk.ID)
			mu.Unlock()
		})

		// Fire twice inside the exact same UTC wall-clock second (12:00:00Z).
		tc194SetClock(fc, t0.Add(100*time.Millisecond))
		s.checkEntries()
		tc194SetClock(fc, t0.Add(200*time.Millisecond))
		s.checkEntries()

		mu.Lock()
		defer mu.Unlock()
		if len(ids) != 2 {
			t.Fatalf("TC-194-04(b): fired %d tasks, want 2", len(ids))
		}
		if ids[0] == ids[1] {
			t.Fatalf("TC-194-04(b): duplicate task IDs in same second: %q == %q", ids[0], ids[1])
		}
		if !strings.HasPrefix(ids[0], "sched-0-1-") || !strings.HasPrefix(ids[1], "sched-0-2-") {
			t.Errorf("TC-194-04(b): task IDs = %v, want sched-0-1-<ts> and sched-0-2-<ts>", ids)
		}
	})
}
