package ui

import (
	"sync"
	"time"
)

// degradedLogRepeat is how often an unchanged degraded state is logged again.
// The line exists so a capture in feed-samples/ can be matched to the decision
// it produced; once an hour still brackets every capture, and the change lines
// mark every transition exactly.
const degradedLogRepeat = time.Hour

// degradedLog decides when a provider's "provider degraded" line is written.
// It used to be written on every poll: 71% of a three-week soak log was that
// one line, repeating the same incident every minute for days, which buried
// everything else in the file and pushed it through rotation in days.
type degradedLog struct {
	mu   sync.Mutex
	last map[string]degradedLogEntry
}

type degradedLogEntry struct {
	sig string
	at  time.Time
}

// verdict for one observation of provider id.
type degradedVerdict int

const (
	degradedSilent  degradedVerdict = iota // unchanged (or still clean): write nothing
	degradedChanged                        // new or changed degraded state: write it
	degradedRepeat                         // unchanged for degradedLogRepeat: write it again
	degradedCleared                        // was degraded, now clean: say so once
)

// observe records provider id's state signature at now ("" = clean) and says
// what, if anything, to log.
func (d *degradedLog) observe(id, sig string, now time.Time) degradedVerdict {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.last == nil {
		d.last = map[string]degradedLogEntry{}
	}
	prev, seen := d.last[id]
	switch {
	case sig == "":
		delete(d.last, id)
		if seen {
			return degradedCleared
		}
		return degradedSilent
	case !seen || prev.sig != sig:
		d.last[id] = degradedLogEntry{sig: sig, at: now}
		return degradedChanged
	case now.Sub(prev.at) >= degradedLogRepeat:
		d.last[id] = degradedLogEntry{sig: sig, at: now}
		return degradedRepeat
	}
	return degradedSilent
}
