package ui

import (
	"testing"
	"time"
)

func TestDegradedLogWritesChangesAndAnHourlyReminder(t *testing.T) {
	var d degradedLog
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	steps := []struct {
		id, sig string
		at      time.Duration
		want    degradedVerdict
	}{
		{"a", "", 0, degradedSilent},                          // clean from the start: nothing
		{"a", "minor|1|x", 0, degradedChanged},                // became degraded
		{"a", "minor|1|x", time.Minute, degradedSilent},       // same, a poll later
		{"b", "major|1|y", time.Minute, degradedChanged},      // another provider is independent
		{"a", "minor|1|x", 59 * time.Minute, degradedSilent},  // still inside the hour
		{"a", "minor|1|x", 60 * time.Minute, degradedRepeat},  // the hourly reminder
		{"a", "minor|1|x", 61 * time.Minute, degradedSilent},  // the reminder restarts the hour
		{"a", "major|1|x", 62 * time.Minute, degradedChanged}, // severity changed
		{"a", "", 63 * time.Minute, degradedCleared},          // cleared, said once
		{"a", "", 64 * time.Minute, degradedSilent},
		{"a", "major|1|x", 65 * time.Minute, degradedChanged}, // back: a change, not a repeat
	}
	for i, s := range steps {
		if got := d.observe(s.id, s.sig, t0.Add(s.at)); got != s.want {
			t.Errorf("step %d (%s %q at +%v) = %v, want %v", i, s.id, s.sig, s.at, got, s.want)
		}
	}
}
