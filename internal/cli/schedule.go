package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// EnvSchedulePath configures a schedule file of recurring/deferred goals the daemon
// fires without an inbound channel message (ADR 065, task 175). Unset = no scheduler.
const EnvSchedulePath = "AGENT_BUILDER_SCHEDULE_PATH"

// schedulerPoll is the maximum poll cap at which the scheduler wakes to re-check
// entries when no earlier entry deadline applies.
const schedulerPoll = time.Minute

// ScheduleEntry is one scheduled goal: either an interval (`every`) or a daily
// time-of-day (`at`), never both. Goal is the goal text fired at each firing.
type ScheduleEntry struct {
	Goal  string
	Every time.Duration // interval; used when IsAt is false
	At    time.Duration // wall-clock HH:MM encoded as h*Hour + m*Minute; used when IsAt is true
	IsAt  bool
}

// scheduleFileEntry is the on-disk JSON shape (either `every` or `at`).
type scheduleFileEntry struct {
	Goal  string `json:"goal"`
	Every string `json:"every,omitempty"`
	At    string `json:"at,omitempty"`
}

type scheduleFile struct {
	Entries []scheduleFileEntry `json:"entries"`
}

// ParseScheduleFile reads and validates a JSON schedule file. Every entry must set
// exactly one of `every` (a Go duration) or `at` ("HH:MM"); both-or-neither, an
// empty goal, or an unparseable value is an error naming the offending entry index.
func ParseScheduleFile(path string) ([]ScheduleEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("schedule: read %q: %w", path, err)
	}
	var sf scheduleFile
	if jerr := json.Unmarshal(data, &sf); jerr != nil {
		return nil, fmt.Errorf("schedule: parse %q: %w", path, jerr)
	}
	out := make([]ScheduleEntry, 0, len(sf.Entries))
	for i, e := range sf.Entries {
		if strings.TrimSpace(e.Goal) == "" {
			return nil, fmt.Errorf("schedule: entry %d has an empty goal", i)
		}
		hasEvery := strings.TrimSpace(e.Every) != ""
		hasAt := strings.TrimSpace(e.At) != ""
		if hasEvery == hasAt {
			return nil, fmt.Errorf("schedule: entry %d must set exactly one of every/at (got every=%q at=%q)", i, e.Every, e.At)
		}
		if hasEvery {
			d, derr := time.ParseDuration(strings.TrimSpace(e.Every))
			if derr != nil || d <= 0 {
				return nil, fmt.Errorf("schedule: entry %d has an invalid every value %q", i, e.Every)
			}
			out = append(out, ScheduleEntry{Goal: e.Goal, Every: d})
			continue
		}
		off, aerr := parseTimeOfDay(strings.TrimSpace(e.At))
		if aerr != nil {
			return nil, fmt.Errorf("schedule: entry %d has an invalid at value %q: %w", i, e.At, aerr)
		}
		out = append(out, ScheduleEntry{Goal: e.Goal, At: off, IsAt: true})
	}
	return out, nil
}

// parseTimeOfDay parses "HH:MM" into a wall-clock hour/minute duration.
func parseTimeOfDay(s string) (time.Duration, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, fmt.Errorf("want HH:MM")
	}
	h, herr := strconv.Atoi(parts[0])
	m, merr := strconv.Atoi(parts[1])
	if herr != nil || merr != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, fmt.Errorf("want HH:MM in 00:00..23:59")
	}
	return time.Duration(h)*time.Hour + time.Duration(m)*time.Minute, nil
}

// targetForDay constructs the DST-safe local wall-clock time on now's calendar day
// corresponding to at (encoded as hour*time.Hour + min*time.Minute). Using time.Date
// directly instead of midnight.Add avoids 1-hour shifts on DST transition days.
func targetForDay(now time.Time, at time.Duration) time.Time {
	totalMinutes := int(at / time.Minute)
	hour := totalMinutes / 60
	min := totalMinutes % 60
	sec := int((at % time.Minute) / time.Second)
	nsec := int(at % time.Second)
	return time.Date(now.Year(), now.Month(), now.Day(), hour, min, sec, nsec, now.Location())
}

// Clock is the scheduler's time seam (mirrors router.Clock), so tests drive firing
// with a fake clock instead of real sleeps.
type Clock interface{ Now() time.Time }

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// Scheduler fires ScheduleEntries via the dispatch seam when the clock crosses each
// entry's interval/daily boundary. It reuses the standard goal-intake path through
// the injected dispatch func; it introduces no parallel dispatch of its own.
type Scheduler struct {
	entries  []ScheduleEntry
	clock    Clock
	dispatch func(supervisor.Task)

	mu        sync.Mutex
	nextEvery []time.Time // per-entry next phase-anchored fire deadline (every entries)
	lastAtDay []string    // per-entry last fired calendar day (at entries)

	seq  atomic.Uint64
	done chan struct{}
}

type scheduledFire struct {
	index int
	now   time.Time
}

// NewScheduler constructs a Scheduler. Phase-anchored nextEvery deadlines are seeded
// one interval after construction, and lastAtDay is pre-seeded for any daily `at`
// target whose wall-clock time on the startup day has already passed so startup or
// restart never retroactively misfires past-time daily jobs (REQ-194-02).
func NewScheduler(entries []ScheduleEntry, clock Clock, dispatch func(supervisor.Task)) *Scheduler {
	if clock == nil {
		clock = realClock{}
	}
	now := clock.Now()
	today := now.Format("2006-01-02")
	s := &Scheduler{
		entries:   entries,
		clock:     clock,
		dispatch:  dispatch,
		nextEvery: make([]time.Time, len(entries)),
		lastAtDay: make([]string, len(entries)),
		done:      make(chan struct{}),
	}
	for i, e := range entries {
		if e.IsAt {
			if !now.Before(targetForDay(now, e.At)) {
				s.lastAtDay[i] = today
			}
			continue
		}
		if e.Every > 0 {
			s.nextEvery[i] = now.Add(e.Every)
		} else {
			s.nextEvery[i] = now
		}
	}
	return s
}

// Run blocks until ctx is cancelled, sleeping dynamically until the earliest
// upcoming entry deadline (bounded by schedulerPoll). It closes the done channel
// on exit so a caller can confirm clean shutdown.
func (s *Scheduler) Run(ctx context.Context) {
	defer close(s.done)
	timer := time.NewTimer(s.nextWait())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.checkEntries()
			timer.Reset(s.nextWait())
		}
	}
}

// nextWait returns the sleep duration until the next scheduled deadline across all
// entries, clamped to [time.Millisecond, schedulerPoll].
func (s *Scheduler) nextWait() time.Duration {
	now := s.clock.Now()
	wait := schedulerPoll

	s.mu.Lock()
	for i, e := range s.entries {
		var d time.Duration
		if e.IsAt {
			target := targetForDay(now, e.At)
			day := now.Format("2006-01-02")
			if s.lastAtDay[i] != day {
				if !now.Before(target) {
					d = 0
				} else {
					d = target.Sub(now)
				}
			} else {
				nextDay := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
				d = targetForDay(nextDay, e.At).Sub(now)
			}
		} else {
			d = s.nextEvery[i].Sub(now)
		}
		if d < wait {
			wait = d
		}
	}
	s.mu.Unlock()

	if wait < time.Millisecond {
		wait = time.Millisecond
	}
	return wait
}

// Done returns a channel closed when Run has returned.
func (s *Scheduler) Done() <-chan struct{} { return s.done }

// checkEntries fires every entry whose phase-anchored interval or daily wall-clock
// boundary the clock has crossed. Test-driven: tests advance a fake clock then call
// this directly.
func (s *Scheduler) checkEntries() {
	now := s.clock.Now()
	var due []scheduledFire

	s.mu.Lock()
	for i := range s.entries {
		e := s.entries[i]
		if e.IsAt {
			target := targetForDay(now, e.At)
			day := now.Format("2006-01-02")
			if !now.Before(target) && s.lastAtDay[i] != day {
				s.lastAtDay[i] = day
				due = append(due, scheduledFire{index: i, now: now})
			}
			continue
		}
		if !now.Before(s.nextEvery[i]) {
			if e.Every <= 0 {
				s.nextEvery[i] = now
			} else {
				missed := now.Sub(s.nextEvery[i]) / e.Every
				s.nextEvery[i] = s.nextEvery[i].Add((missed + 1) * e.Every)
			}
			due = append(due, scheduledFire{index: i, now: now})
		}
	}
	s.mu.Unlock()

	for _, f := range due {
		s.fire(f.index, f.now)
	}
}

// fire builds a deterministic, non-colliding goal Task with a monotonic sequence
// number and hands it to the dispatch seam (the standard goal-intake path).
func (s *Scheduler) fire(i int, now time.Time) {
	if s.dispatch == nil {
		return
	}
	n := s.seq.Add(1)
	id := fmt.Sprintf("sched-%d-%d-%s", i, n, now.UTC().Format(time.RFC3339))
	s.dispatch(supervisor.Task{ID: id, Spec: s.entries[i].Goal})
}

// mergedMessageSource combines a scheduler-produced message channel with the daemon's
// primary inbound MessageSource, so scheduled goals flow through the SAME control-loop
// intake path as channel-originated goals (task 175). When primary hits clean EOF
// (e.g. headless /dev/null stdin) while sched is active, mergedMessageSource disables
// primary and continues serving scheduled ticks until ctx is cancelled (REQ-194-01).
type mergedMessageSource struct {
	primary supervisor.MessageSource
	sched   <-chan supervisor.Message
	ctx     context.Context
	primCh  chan primResult
	started bool
}

type primResult struct {
	msg supervisor.Message
	ok  bool
	err error
}

func newMergedMessageSource(ctx context.Context, primary supervisor.MessageSource, sched <-chan supervisor.Message) *mergedMessageSource {
	if ctx == nil {
		ctx = context.Background()
	}
	return &mergedMessageSource{primary: primary, sched: sched, ctx: ctx}
}

func (m *mergedMessageSource) Next() (supervisor.Message, bool, error) {
	if !m.started {
		m.started = true
		if m.primary != nil {
			primCh := make(chan primResult, 1)
			m.primCh = primCh
			primary := m.primary
			ctx := m.ctx
			go func() {
				for {
					msg, ok, err := primary.Next()
					select {
					case primCh <- primResult{msg: msg, ok: ok, err: err}:
					case <-ctx.Done():
						return
					}
					if err != nil {
						if isParseError(err) {
							continue
						}
						return
					}
					if !ok {
						return
					}
				}
			}()
		}
	}

	for {
		if m.primCh == nil && m.sched == nil {
			return supervisor.Message{}, false, nil
		}
		select {
		case <-m.ctx.Done():
			return supervisor.Message{}, false, nil
		case msg, ok := <-m.sched:
			if !ok {
				m.sched = nil
				continue
			}
			return msg, true, nil
		case r := <-m.primCh:
			if r.err != nil {
				if !isParseError(r.err) {
					m.primCh = nil
				}
				return r.msg, r.ok, r.err
			}
			if !r.ok {
				m.primCh = nil
				if m.sched == nil {
					return supervisor.Message{}, false, nil
				}
				continue
			}
			return r.msg, true, nil
		}
	}
}
