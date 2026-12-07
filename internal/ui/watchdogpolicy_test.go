package ui

import (
	"testing"
	"time"
)

func TestStallThresholdDoublesPerGeneration(t *testing.T) {
	want := []time.Duration{40 * time.Second, 80 * time.Second, 160 * time.Second, 320 * time.Second}
	for gen, w := range want {
		if got := stallThreshold(gen); got != w {
			t.Errorf("stallThreshold(%d) = %v, want %v", gen, got, w)
		}
	}
	if got := stallThreshold(-3); got != watchdogStallAfter {
		t.Errorf("negative generation = %v, want the base threshold", got)
	}
	if got := stallThreshold(99); got != watchdogStallAfter<<maxRelaunchGen {
		t.Errorf("generation past the budget = %v, want it capped", got)
	}
}

func TestWatchdogDecide(t *testing.T) {
	const min = time.Minute
	cases := []struct {
		name string
		in   watchdogInput
		want watchdogAction
	}{
		// The 2026-12-07 storm: a successor that took minutes to paint was
		// judged stalled 60 s in. A startup that has not drained a beat is
		// left alone...
		{"slow startup is not a stall", watchdogInput{sinceStart: 4 * min, stale: 4 * min}, wdWait},
		// ...up to the bound, past which it is judged like anything else.
		{"startup past its bound is judged", watchdogInput{sinceStart: watchdogStartupMax, stale: watchdogStartupMax}, wdRelaunch},
		{"started, inside the fixed grace", watchdogInput{sinceStart: 50 * time.Second, started: true, stale: 45 * time.Second}, wdWait},
		{"fresh beat", watchdogInput{sinceStart: 10 * min, started: true, stale: 5 * time.Second}, wdWait},
		{"gen 0 stall", watchdogInput{sinceStart: 10 * min, started: true, stale: 41 * time.Second}, wdRelaunch},
		{"gen 2 needs 160 s", watchdogInput{sinceStart: 3 * min, started: true, stale: 100 * time.Second, gen: 2}, wdWait},
		{"gen 2 at 160 s", watchdogInput{sinceStart: 3 * min, started: true, stale: 160 * time.Second, gen: 2}, wdRelaunch},
		{"starved stall is deferred", watchdogInput{sinceStart: 10 * min, started: true, stale: 2 * min, starved: true}, wdDefer},
		{"starved past the cap relaunches", watchdogInput{sinceStart: 30 * min, started: true, stale: watchdogStarvedCap, starved: true}, wdRelaunch},
		{"starved but fresh is just waiting", watchdogInput{sinceStart: 10 * min, started: true, stale: 10 * time.Second, starved: true}, wdWait},
	}
	for _, c := range cases {
		if got := watchdogDecide(c.in); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestEffectiveRelaunchGenResetsAfterHealthyRun(t *testing.T) {
	if got := effectiveRelaunchGen(3, time.Minute); got != 3 {
		t.Errorf("young instance gen = %d, want the inherited 3", got)
	}
	if got := effectiveRelaunchGen(3, healthyResetDur+time.Second); got != 0 {
		t.Errorf("healthy instance gen = %d, want 0", got)
	}
}

func TestStarvationProbe(t *testing.T) {
	var s starvationProbe
	if s.starved() {
		t.Error("an empty probe reads starved")
	}
	for range starvationWindow {
		s.record(20 * time.Millisecond)
	}
	if s.starved() {
		t.Error("a punctual ticker reads starved")
	}
	// Two late ticks in thirty are noise (a GC, a page-in), not starvation.
	s.record(3 * time.Second)
	s.record(3 * time.Second)
	if s.starved() {
		t.Errorf("two late ticks read starved (p90 %v)", s.p90())
	}
	for range 5 {
		s.record(2 * time.Second)
	}
	if !s.starved() {
		t.Errorf("seven late ticks in thirty do not read starved (p90 %v)", s.p90())
	}
	if len(s.late) != starvationWindow {
		t.Errorf("window holds %d samples, want %d", len(s.late), starvationWindow)
	}
}
