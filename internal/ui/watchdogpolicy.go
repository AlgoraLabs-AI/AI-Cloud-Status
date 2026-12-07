package ui

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"sync"
	"time"

	"github.com/AlgoraLabs-AI/AI-Cloud-Status/internal/config"
)

// The watchdog's judgment, separated from its clocks so it can be tested.
//
// What it is for, from the soak of v1.1.0 (2026-12-07): five relaunches in 50
// minutes on a machine Task Manager itself was starving (12 253 CPU-seconds in
// half an hour, CPU load 76%). Each successor took minutes to paint, was judged
// stalled 60 s into that startup, and was replaced by another slow startup.
// Nothing in the app was wedged; the machine was. Three changes follow:
//
//   - startup is not judged until the loop has drained its first beat (bounded
//     by watchdogStartupMax), so a slow paint is never mistaken for a wedge;
//   - each relaunch in a chain doubles the stall threshold (40 s, 80 s, 160 s,
//     320 s): a second relaunch on the same symptom is weaker evidence, not
//     stronger;
//   - a starved process (its own 1 s ticker running late) defers the relaunch,
//     because a replacement would start into the same starvation, until the
//     stall reaches watchdogStarvedCap: past that, wedged or not, the window
//     has been dead long enough that a restart is the better bet.
const (
	// watchdogStartupMax bounds how long a startup that never drains a beat is
	// left alone. Past it the loop is judged like any other.
	watchdogStartupMax = 15 * time.Minute
	// watchdogStarvedCap is the stall past which starvation no longer defers.
	watchdogStarvedCap = 10 * time.Minute
	// starvationTick is the starvation probe's period; starvationWindow how many
	// of its latest samples it judges; starvationLate the 90th-percentile
	// lateness that reads as starved.
	starvationTick   = time.Second
	starvationWindow = 30
	starvationLate   = time.Second
	// watchdogMetricsEvery is how often the process metrics are logged while
	// healthy, so a stall's numbers have a baseline beside them in the log.
	watchdogMetricsEvery = time.Hour
)

// watchdogAction is what the watchdog does on one probe.
type watchdogAction int

const (
	wdWait     watchdogAction = iota // nothing to judge (startup, or the beat is fresh)
	wdDefer                          // stalled, but the process is starved: do not relaunch yet
	wdRelaunch                       // stalled: relaunch
)

// stallThreshold is the stall after which a loop in relaunch generation gen is
// judged wedged: watchdogStallAfter doubled per generation.
func stallThreshold(gen int) time.Duration {
	if gen < 0 {
		gen = 0
	}
	if gen > maxRelaunchGen {
		gen = maxRelaunchGen
	}
	return watchdogStallAfter << gen
}

// watchdogInput is everything one judgment reads.
type watchdogInput struct {
	sinceStart time.Duration // since Run started
	started    bool          // the loop has drained a beat since Run started
	stale      time.Duration // age of the last drained beat
	gen        int           // effective relaunch generation (see effectiveRelaunchGen)
	starved    bool          // the process's own clock is running late
}

// watchdogDecide is the watchdog's whole judgment.
func watchdogDecide(in watchdogInput) watchdogAction {
	if !in.started {
		// Startup: nothing is drained yet, so staleness only measures how long
		// the first paint is taking. The fixed 60 s grace is still the floor.
		if in.sinceStart < watchdogStartupMax {
			return wdWait
		}
	} else if in.sinceStart < watchdogStartupGrace {
		return wdWait
	}
	if in.stale < stallThreshold(in.gen) {
		return wdWait
	}
	if in.starved && in.stale < watchdogStarvedCap {
		return wdDefer
	}
	return wdRelaunch
}

// effectiveRelaunchGen is the generation the relaunch budget and the stall
// threshold are judged at: the inherited one, or 0 once this instance has run
// healthily long enough to count as a fresh start.
func effectiveRelaunchGen(inherited int, sinceStart time.Duration) int {
	if sinceStart > healthyResetDur {
		return 0
	}
	return inherited
}

// starvationProbe measures how late this process's own 1 s ticker fires. A
// healthy process wakes within milliseconds; one the OS is not scheduling (CPU
// starved, or paging) wakes seconds late, and so would a relaunched one.
type starvationProbe struct {
	mu   sync.Mutex
	late []time.Duration
}

// record adds one sample, keeping the latest starvationWindow.
func (s *starvationProbe) record(lateness time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.late = append(s.late, lateness)
	if len(s.late) > starvationWindow {
		s.late = s.late[len(s.late)-starvationWindow:]
	}
}

// p90 is the 90th-percentile lateness of the window (0 when empty).
func (s *starvationProbe) p90() time.Duration {
	s.mu.Lock()
	xs := slices.Clone(s.late)
	s.mu.Unlock()
	if len(xs) == 0 {
		return 0
	}
	slices.Sort(xs)
	return xs[(len(xs)*9+9)/10-1] // the ceil(0.9·n)-th smallest
}

// starved reports whether the process is being starved right now.
func (s *starvationProbe) starved() bool { return s.p90() > starvationLate }

// run samples until ctx ends. A gap long enough to be a suspend is not
// lateness: the suspend check owns that case, and counting it here would keep
// the probe "starved" for half a minute after every resume.
func (s *starvationProbe) run(ctx context.Context) {
	defer logPanic("starvationProbe")
	t := time.NewTicker(starvationTick)
	defer t.Stop()
	prev := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			now := time.Now()
			gap := now.Sub(prev)
			prev = now
			if gap >= watchdogStallAfter {
				continue
			}
			s.record(max(0, gap-starvationTick))
		}
	}
}

// logProcessMetrics writes one line of the process's runtime state, plus the
// machine's free memory where the platform reports it.
func logProcessMetrics(msg string, s *starvationProbe, attrs ...any) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	attrs = append(attrs,
		"goroutines", runtime.NumGoroutine(),
		"heap_mb", m.HeapAlloc>>20,
		"sys_mb", m.Sys>>20,
		"num_gc", m.NumGC,
	)
	if s != nil {
		attrs = append(attrs, "tick_late_p90", s.p90().String())
	}
	if pct, ok := systemMemoryAvailablePct(); ok {
		attrs = append(attrs, "sys_mem_avail_pct", pct)
	}
	slog.Info(msg, attrs...)
}

// watchdogDumpFile is where a stall's goroutine dump goes (overwritten by the
// next stall: the latest is the one worth reading). Listed in diagnosticFiles.
const watchdogDumpFile = "watchdog-goroutines.txt"

// dumpGoroutines writes every goroutine's stack to the data folder, so a stall
// that ends in a relaunch leaves behind what the wedged loop was doing.
func dumpGoroutines() {
	dir, err := config.Dir()
	if err != nil {
		return
	}
	path := filepath.Join(dir, watchdogDumpFile)
	f, err := os.Create(path)
	if err != nil {
		slog.Warn("watchdog: could not write the goroutine dump", "err", err)
		return
	}
	defer f.Close()
	if err := pprof.Lookup("goroutine").WriteTo(f, 2); err != nil {
		slog.Warn("watchdog: goroutine dump failed", "err", err)
		return
	}
	slog.Info("watchdog: goroutine dump written", "path", path)
}
