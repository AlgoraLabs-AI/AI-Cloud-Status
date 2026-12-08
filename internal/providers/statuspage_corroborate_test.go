package providers

import (
	"testing"
	"time"
)

func TestStatuspageCorroborate(t *testing.T) {
	const quiet = statuspageQuietAfter + time.Minute
	const busy = statuspageQuietAfter - time.Minute
	cases := []struct {
		name               string
		impact, comp, page Severity
		since              time.Duration
		known              bool
		want               Severity
	}{
		{"worked incident keeps its impact against a lower page", SevCritical, SevMinor, SevMinor, busy, true, SevCritical},
		{"worked incident keeps its impact with every component operational", SevCritical, SevNone, SevNone, busy, true, SevCritical},
		{"quiet incident falls to the page's level", SevCritical, SevNone, SevMajor, quiet, true, SevMajor},
		{"quiet incident over a minor page falls to minor", SevMajor, SevMinor, SevMinor, quiet, true, SevMinor},
		{"quiet incident never falls below minor", SevMajor, SevNone, SevNone, quiet, true, SevMinor},
		{"quiet incident the page backs keeps its impact", SevMajor, SevNone, SevMajor, quiet, true, SevMajor},
		{"a worse component raises a quiet incident", SevMajor, SevCritical, SevMinor, quiet, true, SevCritical},
		{"a worse component raises a worked incident", SevMinor, SevMajor, SevMinor, busy, true, SevMajor},
		{"quiet never raises a minor impact", SevMinor, SevNone, SevNone, quiet, true, SevMinor},
		{"quiet keeps a none impact none", SevNone, SevNone, SevNone, quiet, true, SevNone},
		{"no timestamp: the impact stands", SevMajor, SevNone, SevNone, 0, false, SevMajor},
		{"exactly at the horizon is still worked", SevMajor, SevNone, SevNone, statuspageQuietAfter, true, SevMajor},
	}
	for _, c := range cases {
		if got := statuspageCorroborate(c.impact, c.comp, c.page, c.since, c.known); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// captureAt parses a fixture as of the moment the app archived it.
func captureAt(t *testing.T, name, stamp string) Result {
	t.Helper()
	at, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		t.Fatal(err)
	}
	res, err := parseStatuspageAt(readFixture(t, name), at)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(res.Incidents) != 1 {
		t.Fatalf("%s: %d incidents, want 1", name, len(res.Incidents))
	}
	return res
}

// TestStatuspageQuietInflatedIncidentIsNotAnOutage replays the capture that
// kept Anthropic red for six days: "Claude for Microsoft 365 add-in missing
// for some users", filed major, page minor, component degraded, last updated
// three days before this capture. It is degraded, not an outage.
func TestStatuspageQuietInflatedIncidentIsNotAnOutage(t *testing.T) {
	res := captureAt(t, "statuspage_anthropic_quiet_major.json", "2026-11-30T20:30:54Z")
	if got := res.Incidents[0].Severity; got != SevMinor {
		t.Errorf("quiet major incident = %v, want minor", got)
	}
}

// TestStatuspageWorkedEscalationStillAlerts replays GitHub raising "Delays for
// Pull Requests and Webhook deliveries" to critical while its page said minor
// and its components degraded. GitHub was updating it every few minutes and
// it lasted 3.5 h: it must stay an outage while it is worked, and the same
// payload left untouched for hours is the shape that decays.
func TestStatuspageWorkedEscalationStillAlerts(t *testing.T) {
	res := captureAt(t, "statuspage_github_escalated_critical.json", "2026-10-21T15:59:29Z")
	if got := res.Incidents[0].Severity; got != SevCritical {
		t.Errorf("worked critical incident = %v, want critical", got)
	}
	later := captureAt(t, "statuspage_github_escalated_critical.json", "2026-10-21T19:00:00Z")
	if got := later.Incidents[0].Severity; got != SevMinor {
		t.Errorf("same incident three hours without an update = %v, want minor (the page's level)", got)
	}
}

// TestStatuspageComponentStatusIsReadLive: an incident's own component entry
// is a snapshot; the page's component list is current, and wins by ID.
func TestStatuspageComponentStatusIsReadLive(t *testing.T) {
	feed := `{"status":{"indicator":"minor","description":"x"},
	  "components":[{"id":"c1","name":"API","status":"major_outage"}],
	  "incidents":[{"name":"API errors","status":"investigating","impact":"minor",
	    "created_at":"2026-12-07T10:00:00Z","updated_at":"2026-12-07T10:00:00Z",
	    "components":[{"id":"c1","name":"API","status":"degraded_performance"}]}]}`
	at := time.Date(2026, 12, 7, 10, 5, 0, 0, time.UTC)
	res, err := parseStatuspageAt([]byte(feed), at)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Incidents[0].Severity; got != SevCritical {
		t.Errorf("incident over a live major_outage component = %v, want critical", got)
	}
}
