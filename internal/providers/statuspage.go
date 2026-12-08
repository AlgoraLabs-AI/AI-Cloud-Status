package providers

import (
	"encoding/json"
	"errors"
	"time"
)

// init self-registers the Atlassian Statuspage adapter. Statuspage-backed
// providers (OpenAI, Anthropic, Cloudflare, GitHub, Bitbucket, …) each live in
// their own file and only need a Register call.
func init() {
	RegisterParser(KindStatuspage, func(_ Provider, data []byte, now time.Time) (Result, error) {
		return parseStatuspageAt(data, now)
	})
}

// statuspageSummary models the relevant subset of an Atlassian Statuspage
// /api/v2/summary.json response.
//
// Status is a POINTER so its absence can be told apart from an empty value.
// Without that, `{"message":"Forbidden"}`, a WAF's JSON interstitial, or a page
// that quietly migrated off the Statuspage schema all unmarshal cleanly into a
// zero struct: indicator "" maps to SevNone and the provider paints green with
// no error. instatus.go's own header records that this already happened once —
// Perplexity moved to Instatus and "made the Statuspage parser silently read
// always operational".
type statuspageSummary struct {
	Status *struct {
		Indicator   string `json:"indicator"`
		Description string `json:"description"`
	} `json:"status"`
	// Components is the page's live component list; an incident's own
	// component entries are snapshots, so a component's CURRENT status is
	// read from here by ID when the page lists it.
	Components []statuspageComponent `json:"components"`
	Incidents  []struct {
		Name       string                `json:"name"`
		Status     string                `json:"status"`
		Impact     string                `json:"impact"`
		Shortlink  string                `json:"shortlink"`
		CreatedAt  string                `json:"created_at"`
		UpdatedAt  string                `json:"updated_at"`
		Components []statuspageComponent `json:"components"`
		// IncidentUpdates are the human update messages, newest first.
		IncidentUpdates []struct {
			Body      string `json:"body"`
			CreatedAt string `json:"created_at"`
		} `json:"incident_updates"`
	} `json:"incidents"`
}

// statuspageComponent is one component entry, on the page or on an incident.
type statuspageComponent struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// statuspageQuietAfter is how long an incident may go without an update before
// its impact stops speaking for itself. See statuspageCorroborate.
const statuspageQuietAfter = 2 * time.Hour

// statuspageComponentSeverity maps a component status onto the severity scale.
// Unknown statuses read as none: a component is evidence only when it says
// something definite.
func statuspageComponentSeverity(status string) Severity {
	switch status {
	case "degraded_performance":
		return SevMinor
	case "partial_outage":
		return SevMajor
	case "major_outage":
		return SevCritical
	default: // operational, under_maintenance, unknown
		return SevNone
	}
}

// statuspageCorroborate decides an unresolved incident's severity from the
// impact its author set, the worst current status of the components it names
// (comp), the page's own indicator (page), and how long the incident has gone
// without an update (quiet; quietKnown is false when the feed gives no time).
//
// The impact is a judgment typed when the incident is filed and rarely lowered
// afterwards. Three weeks of captures (2026-11/12) show it overstating in one
// recognisable shape: Anthropic filed "major" for "Claude for Microsoft 365
// add-in missing for some users" while its page said minor and the component
// degraded, then left it untouched for a day at a time — six days of a red row
// and an outage alert. Its other false reds (platform.claude.com errors, Apple
// sign-up, meetings) share the shape: median 6 h to 4 days between updates.
// Every real major/critical incident in the same corpus — GitHub, OpenAI,
// Anthropic's own model errors — was updated at least every 40-60 minutes, and
// neither the page nor the components are a safe witness against it: GitHub
// raised "Delays for Pull Requests and Webhook deliveries" to critical for 3.5
// hours with its page at minor and its components merely degraded.
//
// So the impact stands while someone is working the incident. Once it has gone
// statuspageQuietAfter without an update and the page does not back it, it
// falls to the page's level, never below minor and never above the impact. A
// component worse than the impact raises it either way: that is the
// provider's own current state.
func statuspageCorroborate(impact, comp, page Severity, quiet time.Duration, quietKnown bool) Severity {
	if !quietKnown || quiet <= statuspageQuietAfter || page >= impact {
		return max(impact, comp)
	}
	return max(comp, min(impact, max(page, SevMinor)))
}

// parseStatuspage reads status.indicator and the list of unresolved incidents,
// as of the wall clock.
func parseStatuspage(data []byte) (Result, error) {
	return parseStatuspageAt(data, time.Now())
}

// parseStatuspageAt is parseStatuspage as of now (see ParseFunc).
func parseStatuspageAt(data []byte, now time.Time) (Result, error) {
	var s statuspageSummary
	if err := json.Unmarshal(decodeFeed(data), &s); err != nil {
		return Result{}, err
	}
	if s.Status == nil {
		return Result{}, errors.New("statuspage: response carries no status object")
	}

	page := statuspageIndicatorSeverity(s.Status.Indicator)
	live := make(map[string]string, len(s.Components))
	for _, c := range s.Components {
		if c.ID != "" {
			live[c.ID] = c.Status
		}
	}

	res := Result{
		Severity: page,
		Summary:  s.Status.Description,
	}
	for _, inc := range s.Incidents {
		if statuspageIncidentUnresolved(inc.Status) {
			// Statuspage incidents are not region-scoped (the feed exposes no
			// region data), so they are recorded as global. The per-incident
			// impact uses the same vocabulary as the top-level indicator.
			var comps []string
			comp := SevNone
			for _, c := range inc.Components {
				if c.Name != "" {
					comps = append(comps, c.Name)
				}
				st := c.Status
				if cur, ok := live[c.ID]; ok {
					st = cur
				}
				comp = max(comp, statuspageComponentSeverity(st))
			}
			created := parseStatuspageTime(inc.CreatedAt)
			updated := parseStatuspageTime(inc.UpdatedAt)
			last := updated
			if last.IsZero() {
				last = created
			}
			// Latest update note: the feed orders updates newest-first, but pick
			// by timestamp so an out-of-order feed can't surface a stale note.
			note, noteAt := "", time.Time{}
			for _, u := range inc.IncidentUpdates {
				if at := parseStatuspageTime(u.CreatedAt); u.Body != "" && (note == "" || at.After(noteAt)) {
					note, noteAt = u.Body, at
				}
			}
			res.Incidents = append(res.Incidents, Incident{
				Summary:    inc.Name,
				Severity: statuspageCorroborate(statuspageIndicatorSeverity(inc.Impact),
					comp, page, now.Sub(last), !last.IsZero()),
				Components: comps,
				Started:    created,
				Updated:    updated,
				Note:       plainNote(note),
				URL:        inc.Shortlink,
			})
		}
	}
	// A MINOR page indicator with ZERO unresolved incidents is component-state
	// noise, not an outage anyone is acting on: Cloudflare chronically reports
	// "minor" from its perpetually re-routed PoP components while posting no
	// incident, which showed a "Degraded" row whose own detail said "No active
	// incidents". Only minor is suppressed — a major/critical indicator without
	// an incident (components flipped before/without an incident post) is a real
	// outage signal and must keep alerting.
	if len(res.Incidents) == 0 && res.Severity <= SevMinor {
		res.Severity = SevNone
	}
	return res, nil
}

// parseStatuspageTime parses an Atlassian Statuspage timestamp (RFC 3339), or
// returns the zero time when the field is empty or unparseable.
func parseStatuspageTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

func statuspageIndicatorSeverity(indicator string) Severity {
	switch indicator {
	case "none", "":
		return SevNone
	case "minor":
		return SevMinor
	case "major":
		return SevMajor
	case "critical":
		return SevCritical
	default:
		// Unknown indicators are treated conservatively as minor.
		return SevMinor
	}
}

// statuspageIncidentUnresolved reports whether an incident is still active.
func statuspageIncidentUnresolved(status string) bool {
	switch status {
	case "resolved", "postmortem", "completed":
		return false
	default:
		return true
	}
}
