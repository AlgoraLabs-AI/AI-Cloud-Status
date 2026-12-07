// Package audit re-derives ground truth from the app's own evidence trail —
// feed-samples/ raw captures and alert-log.jsonl — to answer, with citations,
// whether every real major-severity incident a provider's feed ever reported
// produced a correctly matched outage alert (and recovery, if resolved), and
// to flag providers that have gone suspiciously long without ever reporting
// anything. It is deliberately Fyne-free (no dependency on internal/ui) so it
// can be driven by a fast, GUI-less CLI (cmd/alertaudit).
package audit

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/AlgoraLabs-AI/AI-Cloud-Status/internal/alertlog"
	"github.com/AlgoraLabs-AI/AI-Cloud-Status/internal/config"
	"github.com/AlgoraLabs-AI/AI-Cloud-Status/internal/history"
	"github.com/AlgoraLabs-AI/AI-Cloud-Status/internal/monitor"
	"github.com/AlgoraLabs-AI/AI-Cloud-Status/internal/providers"
)

// captureTimeFormat mirrors providers/feedcapture.go's filename timestamp
// layout exactly — it must be kept in sync with that package.
const captureTimeFormat = "20060102-150405"

// minTolerance is the floor for how far apart a capture and the alert-log
// transition it's checked against may drift and still count as the same
// event — covers the ordinary capture-happens-just-before-the-alert-is-
// recorded ordering (see provider.go's Checker.Check, which captures before
// the caller records the alert) plus general poll-cadence slack.
const minTolerance = 5 * time.Minute

// openWindowHorizon bounds how long an outage window may be believed to still
// be open on evidence alone.
//
// It exists because two different silences look identical in the alert log: an
// outage that is genuinely ongoing, and one whose recovery was never recorded
// because the app was closed when the provider cleared (OutageTracker keeps its
// state in memory only). Without a bound, the second case poisoned every later
// verdict — interval.covers reads a zero End as +infinity, so ONE unrecovered
// window certified every subsequent major capture, for months, as already
// alerted. That is the worst possible failure for an auditing tool: reporting
// "all clear" exactly when something was missed.
//
// A day is well past any real outage this app polls for, and comfortably past
// the gap a laptop being closed overnight produces. Past it, the honest reading
// is that the window's evidence ran out — not that it still covers everything.
const openWindowHorizon = 24 * time.Hour

// Capture is one feed-samples/ file re-parsed with the CURRENTLY REGISTERED
// adapter — deliberately ignoring FeedCapture's own filename label, which
// reads a feed's page-level indicator rather than each incident's own impact
// and can disagree with it (confirmed during a 2026-07-31 manual audit).
// Because it re-parses with today's adapter, a Capture reflects "what the
// CURRENT parser makes of this payload", not necessarily what the parser in
// production at capture time actually decided — a later Finding should be
// read as "current parser vs. historical alert trail", not as absolute proof
// of a historical miss (an intervening parser fix or regression can produce
// an apparent mismatch that isn't one).
type Capture struct {
	Provider string
	Path     string
	Time     time.Time
	Severity providers.Severity
	Summary  string
	ParseErr error
}

// Outcome classifies how a true-major Capture relates to the alert-log.
type Outcome int

const (
	// Matched: an outage window (delivered, not suppressed) covered this capture.
	Matched Outcome = iota
	// SuppressedOutcome: an outage window covered this capture, but delivery
	// was suppressed (muted, DND, deactivated regions, offline) — not a bug.
	SuppressedOutcome
	// PreAlertlog: the capture predates alert-log's oldest entry, so it could
	// never have a matching line — a coverage gap, not a processing miss.
	PreAlertlog
	// Uncovered: no outage window (delivered or suppressed) was found near
	// this capture at all — the one outcome worth a human looking at.
	Uncovered
)

func (o Outcome) String() string {
	switch o {
	case Matched:
		return "matched"
	case SuppressedOutcome:
		return "suppressed"
	case PreAlertlog:
		return "pre-alertlog"
	case Uncovered:
		return "UNCOVERED"
	default:
		return "unknown"
	}
}

// Finding is one true-major Capture and how it was (or wasn't) covered.
type Finding struct {
	Capture Capture
	Outcome Outcome
	Reason  string // suppression reason, populated only for SuppressedOutcome
}

// MissingRecovery is an outage whose recovery was never logged in
// alert-log.jsonl, even though a LATER capture of the same provider's feed
// shows the incident had actually cleared (severity dropped back below
// Major). Surfaced as its own finding because an open-ended interval
// (interval.covers treats a zero End as +infinity) would otherwise silently
// "cover" every subsequent capture forever, masking a genuinely new, unrelated
// major incident as if it were still part of the old one — see
// boundOpenIntervals.
type MissingRecovery struct {
	// Kind separates the ways a window ends without a logged recovery. Its zero
	// value, KindUnset, asserts nothing — only ClearedByCapture carries ClearedAt.
	Kind  MissingRecoveryKind
	Start time.Time // when alert-log recorded the outage opening
	// ClearedAt is the later capture proving it actually resolved. Set ONLY for
	// ClearedByCapture; for BoundedByHorizon no such capture exists and this
	// stays zero. Read Kind — never ClearedAt.IsZero(). A formatter that printed
	// this field unconditionally is what emitted the literal
	// "cleared by 0000-12-31 21:00:00", asserting a clearance nobody observed.
	ClearedAt time.Time
}

// MissingRecoveryKind separates the two ways an outage window ends without a
// logged recovery. They are different findings and must not read alike.
//
// A discriminator rather than a second timestamp on purpose: a "BoundedAt" field
// would carry the auditor's own horizon POLICY inside a finding about the
// incident, and the zero-value hazard would just move to the other branch.
type MissingRecoveryKind int

const (
	// KindUnset is the zero value ON PURPOSE, and it asserts nothing.
	//
	// The original defect in this file was a formatter printing a zero ClearedAt
	// as a real clearance time. Making the ASSERTING kind the zero value would
	// leave that one careless `MissingRecovery{Start: x}` away from returning —
	// forever, in every future formatter, decode path and copy. Defending each
	// consumer with an `IsZero()` guard patches the call sites; making the zero
	// value non-asserting removes the class.
	KindUnset MissingRecoveryKind = iota
	// ClearedByCapture: a later capture read below Major, so the feed proves the
	// incident really did resolve and only the recovery ALERT is missing — a
	// delivery/logging gap, not a false outage.
	ClearedByCapture
	// BoundedByHorizon: nothing ever corroborated the window closing, and the
	// record continued past the point it stopped being supported, so the window
	// was closed by policy to stop it certifying every later capture. There is NO
	// evidence the incident cleared; it may still be open right now.
	BoundedByHorizon
)

// ProviderReport summarizes one provider's audit.
type ProviderReport struct {
	ID                string
	Name              string
	Enabled           bool
	HasPublicFeed     bool // Provider.Optional==false, i.e. expected to always have a feed
	TotalCaptures     int
	ParseErrors       int       // captures the CURRENT adapter fails to parse at all
	LastCaptureTime   time.Time // zero if never captured anything
	LastAlertTime     time.Time // zero if never in alert-log
	Findings          []Finding // only true-major captures, chronological
	MissingRecoveries []MissingRecovery
	// Coverage is this provider's attendance record from history.json, and
	// HasCoverage says whether one exists at all. This is a DIFFERENT evidence
	// tier from everything above it: captures and the alert log are written only
	// when diagnostics are enabled, while history is ordinary user state that is
	// always written. Keep the two apart when reporting — see Report.
	Coverage    history.CoverageEntry
	HasCoverage bool
	// CoverageDropped says this provider HAD a coverage entry and the reader
	// discarded it as clock damage: HasCoverage is false for a LOSS, not a gap,
	// and the row must say so rather than "never polled".
	CoverageDropped bool
}

// FeedVerdict is the three-way answer NeverCaptured could never give.
type FeedVerdict int

const (
	// FeedUnknown: nothing conclusive. No coverage record at all, or a run of
	// failures too short to call sustained. NOT a fault.
	FeedUnknown FeedVerdict = iota
	// FeedHealthy: the last attempt that told us ANYTHING was a successful read.
	//
	// Not "the most recent attempt" — blind and skipped polls are attempts that
	// carry no information, and a run of them after a real success leaves the
	// last thing we actually learned still being that success. Staleness is what
	// bounds how long that stays a fair answer, and it is measured from the same
	// informative observation rather than from the attempt count.
	FeedHealthy
	// FeedBroken: attempts keep failing and none has succeeded since. This is the
	// case that used to be indistinguishable from "genuinely operational all
	// window", and the reason the audit could not tell the two apart.
	FeedBroken
)

// sustainedFailureAttempts is how many consecutive failed polls it takes before
// a feed is called broken rather than merely failing right now.
//
// A count, not a duration, because a poll round has no fixed length: a round in
// which a provider is timing out costs several times a healthy one, so any
// wall-clock threshold derived from the configured interval understates the real
// elapsed time by a wide and variable margin. What the verdict actually needs is
// "this was not one bad look", and consecutive attempts say that directly.
const sustainedFailureAttempts = 10

// FeedVerdict classifies whether this provider's feed can actually be read,
// from the attendance record rather than by inferring it from an absence.
//
// It keys on the CURRENT run of failures, not on whether a success has ever been
// recorded. "Has ever succeeded" is useless as a health signal: any working
// launch stamps LastSuccess within a minute, so after the first successful poll
// of the provider's life it is permanently non-zero — a verdict resting on it
// could never report a fault again, least of all for a feed that worked fine for
// months and then broke.
//
// It deliberately does not look at Findings or captures: those are the tier that
// only exists when diagnostics are on, and mixing the two is what made the old
// advisory untrustworthy.
// It takes `now` rather than reading a clock, so a verdict is reproducible and a
// caller cannot get a different answer than the report it is printing.
func (r ProviderReport) FeedVerdict(now time.Time) FeedVerdict {
	cov := r.Coverage
	switch {
	case !r.HasCoverage || cov.LastAttempt.IsZero():
		return FeedUnknown
	case cov.LastAttempt.After(now.Add(history.CoverageFutureSlack)):
		// A record stamped ahead of now is clock damage, not an observation. It
		// matters here and not only at load because the staleness escape below
		// measures elapsed time: against a future stamp that value is negative,
		// so an arbitrarily old verdict would be asserted as current forever with
		// no way out.
		return FeedUnknown
	case cov.LastInformative.IsZero():
		// Attempts were made and every single one was blind or skipped, so
		// nothing was ever learned about this feed. Calling that healthy would
		// assert a reading that never happened.
		return FeedUnknown
	case now.Sub(cov.LastInformative) > coverageFreshness:
		// Nothing has been LEARNED in a long time. Measured from the last
		// informative observation, not the last attempt: a machine offline for
		// months still attempts every round, so an attempt-based rule would call
		// a months-old verdict current.
		return FeedUnknown
	case cov.ConsecutiveFailures >= sustainedFailureAttempts:
		return FeedBroken
	case cov.ConsecutiveFailures > 0:
		// Failing, but not for long enough to assert it. One bad poll is not
		// evidence of a broken feed.
		return FeedUnknown
	case cov.LastSuccess.Equal(cov.LastInformative):
		// The last thing actually learned was a successful read. CHECKED, not
		// inferred from "no failures outstanding".
		//
		// This check was removed once as unreachable, on the reasoning that only a
		// success clears the failure count. A later change to the recorder made it
		// reachable — a reset that declines to count leaves zero failures with a
		// FAILURE as the last informative observation — and the verdict then
		// asserted a read that never happened, which is the whole class this file
		// exists to prevent. An invariant enforced in another package is not an
		// invariant; it is an assumption with a footnote.
		return FeedHealthy
	default:
		return FeedUnknown
	}
}

// coverageFreshness bounds how long a coverage record is allowed to speak for
// the present. Past it the audit reports "unknown" rather than repeating a
// months-old verdict about a provider nobody has polled since.
const coverageFreshness = 7 * 24 * time.Hour

// FeedFault reports a coverage-tier fault worth failing the run over.
//
// The exit code and the printed report must both come from HERE. Deriving the
// condition independently in two places is how a run ends up exiting 1 while its
// own report says nothing was found.
func (r ProviderReport) FeedFault(now time.Time) bool {
	return r.Enabled && r.HasPublicFeed && r.FeedVerdict(now) == FeedBroken
}

// UncoveredCount returns how many Findings are genuinely Uncovered.
func (r ProviderReport) UncoveredCount() int {
	n := 0
	for _, f := range r.Findings {
		if f.Outcome == Uncovered {
			n++
		}
	}
	return n
}

// NeverCaptured reports whether an enabled, feed-backed provider has zero
// captures on record at all — the advisory signal for "this provider's feed
// request or parser might be broken", distinct from "genuinely always
// operational" (which would still be expected to produce an occasional minor
// blip or at least a few captures over a long enough window).
func (r ProviderReport) NeverCaptured() bool {
	return r.Enabled && r.HasPublicFeed && r.TotalCaptures == 0
}

// AllCapturesUnparseable reports whether EVERY capture on record failed to
// parse with the currently registered adapter — the strongest available
// signal that this provider's parser is broken right now (a live check would
// currently be silently landing on parse-error too, invisible to Findings,
// which only ever look at successfully parsed captures).
func (r ProviderReport) AllCapturesUnparseable() bool {
	return r.TotalCaptures > 0 && r.ParseErrors == r.TotalCaptures
}

// HistoryFile is history.json as both audit sections see it: read once, by
// LoadHistory, and handed to Run and RunContinuity.
//
// One read, not one per section, for two reasons. The file is megabytes on a
// mature install — every retained sample — and the provider section used to
// decode only the coverage key while the continuity section decoded the whole
// thing, so the audit parsed it twice. And the running app rewrites the file on
// every save: two reads can see two different versions, and then the two
// sections of one report describe two different files.
//
// Hist is never nil; it is empty when the file is absent or unreadable, and
// Found and Err say which (see history.LoadFile for the three states).
type HistoryFile struct {
	Hist  *history.History
	Found bool
	// Dropped names the checks whose coverage entry was discarded as clock
	// damage, so the report can mark THEIR rows as a loss.
	Dropped []string
	Err     error
}

// hist returns the History to read, never nil: a zero HistoryFile reads as an
// absent file rather than dereferencing nothing.
func (f HistoryFile) hist() *history.History {
	if f.Hist == nil {
		return history.New(history.DefaultCapacity)
	}
	return f.Hist
}

// LoadHistory reads dir's history.json for the audit. Nothing here is fatal —
// each section decides what an unreadable file means for its own evidence.
func LoadHistory(dir string) HistoryFile {
	h, found, dropped, err := history.LoadFile(filepath.Join(dir, "history.json"), history.DefaultCapacity)
	return HistoryFile{Hist: h, Found: found, Dropped: dropped, Err: err}
}

// Report is the full audit result.
type Report struct {
	GeneratedAt   time.Time
	AlertLogStart time.Time // zero if alert-log.jsonl doesn't exist / is empty
	Providers     []ProviderReport
	// HistoryPresent says whether the coverage tier can ANSWER: history.json was
	// there, it parsed, and it holds at least one coverage entry. Whether the
	// file merely exists is HistoryFound's job.
	//
	// It is reported separately from the alert log and the captures because the
	// three are NOT the same grade of evidence: alert-log.jsonl and feed-samples/
	// are written only while diagnostics are enabled and are absent on a default
	// install, while history.json is ordinary user state and is always written.
	// A reader that cannot see which tier a verdict came from will trust a green
	// report whose entire capture corpus was empty.
	//
	// The third condition matters because an install upgraded to this build has a clean,
	// parseable history.json with no coverage key at all, and calling that "tier
	// present" while every verdict resolves to unknown is the contradiction the
	// tier line exists to prevent.
	//
	// The other two make the three failure modes distinguishable, because a
	// consumer that cannot tell them apart reports an evidence LOSS as a gap:
	//   HistoryFound=false                     -> no file
	//   HistoryFound=true, HistoryErr!=""      -> present, unreadable (loss)
	//   HistoryFound=true, HistoryErr=="",
	//     HistoryPresent=false                 -> readable, no coverage yet
	HistoryPresent bool
	HistoryFound   bool
	HistoryErr     string
	// CoverageDropped counts entries the reader discarded as clock damage
	// (stamped beyond CoverageFutureSlack). Without it an install whose every
	// entry was dropped reads as "no coverage record yet" — a LOSS reported as a
	// gap, the confusion the tier line exists to prevent.
	CoverageDropped int
	// DiagnosticsEnabled is config.json's own answer, so a report never has to
	// infer "diagnostics are off" from an empty corpus. The two causes of an
	// empty capture tier — never switched on, or switched on and genuinely quiet
	// — need different responses from a reader, and the config distinguishes them
	// without guessing.
	DiagnosticsEnabled bool
}

// transition is one alert-log line for a provider, restricted to the
// outage/recovery event kind (OutageTracker's "Provider outage" / "Provider
// recovered" titles) — the same titles both provider checks and custom URL
// checks use, but URL checks carry a "url-…" id that never matches a
// registered provider ID, so filtering by known provider ID alone already
// excludes them without any extra title/kind field.
type transition struct {
	Time       time.Time
	Outage     bool // true = opens an outage window, false = closes one
	Suppressed string
}

// interval is one reconstructed outage window: [Start, End). End is the zero
// Time when the window is still open (no recovery seen yet, or still ongoing
// as of the alert-log's end).
type interval struct {
	Start, End time.Time
	Suppressed string
}

// covers reports whether t falls within the interval, widened by tolerance on
// both ends (an open-ended interval's End counts as +infinity).
func (iv interval) covers(t time.Time, tolerance time.Duration) bool {
	if t.Before(iv.Start.Add(-tolerance)) {
		return false
	}
	if iv.End.IsZero() {
		return true
	}
	return !t.After(iv.End.Add(tolerance))
}

// distance returns how far t sits outside the interval's STRICT [Start,End]
// bounds (zero tolerance) — zero when t already falls inside without needing
// any tolerance at all. Used to break ties when tolerance windows around
// multiple distinct intervals overlap, so the CLOSEST interval wins rather
// than whichever happens to appear first in the slice.
func (iv interval) distance(t time.Time) time.Duration {
	if t.Before(iv.Start) {
		return iv.Start.Sub(t)
	}
	if !iv.End.IsZero() && t.After(iv.End) {
		return t.Sub(iv.End)
	}
	return 0
}

// Run audits the app data directory dir (normally config.Dir()) and returns a
// full Report. regions is the CURRENT config's regions-of-interest — applied
// exactly as live alerting applies it (Result.SeverityInRegions), so the
// audit's notion of "true major" matches what the app itself would have
// alerted on, not an unfiltered global severity that could flag a region
// outside the user's configured interest as a false miss. Note this uses
// TODAY's region configuration for captures of any age; an older capture
// audited against a since-changed region list is a known limitation (no
// historical config snapshots exist to do better).
//
// hist is dir's history.json, loaded ONCE by the caller (LoadHistory) and shared
// with RunContinuity, which needs the same file for its sample series.
func Run(dir string, hist HistoryFile) (Report, error) {
	if fi, err := os.Stat(dir); err != nil {
		return Report{}, fmt.Errorf("app data directory: %w", err)
	} else if !fi.IsDir() {
		return Report{}, fmt.Errorf("app data directory %s is not a directory", dir)
	}

	cfg, err := loadConfig(dir)
	if err != nil {
		return Report{}, fmt.Errorf("load config: %w", err)
	}

	byID := map[string]providers.Provider{}
	for _, p := range providers.Default() {
		byID[p.ID] = p
	}

	entries, alertStart, err := loadAlertLog(alertlog.Path(dir))
	if err != nil {
		return Report{}, fmt.Errorf("load alert log: %w", err)
	}
	transitionsByID := map[string][]transition{}
	lastAlertByID := map[string]time.Time{}
	for _, e := range entries {
		if e.ID == "" {
			continue // app-wide connectivity alert, not provider-scoped
		}
		if _, known := byID[e.ID]; !known {
			continue // e.g. a custom URL check id — out of scope for this audit
		}
		if e.Title != monitor.TitleProviderOutage && e.Title != monitor.TitleProviderRecovered {
			continue
		}
		transitionsByID[e.ID] = append(transitionsByID[e.ID], transition{
			Time: e.Time, Outage: !e.Recovery, Suppressed: e.Suppressed,
		})
		if e.Time.After(lastAlertByID[e.ID]) {
			lastAlertByID[e.ID] = e.Time
		}
	}

	tolerance := minTolerance
	if s := cfg.IntervalSeconds; s > 0 {
		if t := time.Duration(s) * time.Second * 3; t > tolerance {
			tolerance = t
		}
	}

	// The coverage tier. history.json is a separate witness from the capture and
	// alert-log corpora above and stays separate all the way to the exit code: it
	// is user state written on every poll, so it is the only witness that exists
	// on an install with diagnostics off.
	//
	// A failed read is non-fatal but must not be silent: a present-but-corrupt
	// file has to report as unreadable, not as absent, and certainly not as
	// "coverage tier present" while yielding no verdicts.
	histErr := ""
	if hist.Err != nil {
		histErr = hist.Err.Error()
	}

	feedSamplesDir := filepath.Join(dir, "feed-samples")
	report := Report{
		GeneratedAt:        time.Now(),
		AlertLogStart:      alertStart,
		HistoryPresent:     hist.Found && hist.Err == nil && hist.hist().CoverageCount() > 0,
		HistoryFound:       hist.Found,
		HistoryErr:         histErr,
		CoverageDropped:    len(hist.Dropped),
		DiagnosticsEnabled: cfg.DebugLogging,
	}
	for _, p := range providers.Default() {
		captures, err := loadCaptures(filepath.Join(feedSamplesDir, p.ID), p, cfg.Regions)
		if err != nil {
			return Report{}, fmt.Errorf("load captures for %s: %w", p.ID, err)
		}
		windows := intervalsFrom(transitionsByID[p.ID])
		windows, missing := boundOpenIntervals(windows, captures, tolerance)

		pr := ProviderReport{
			ID:                p.ID,
			Name:              p.Name,
			Enabled:           cfg.IsEnabled(p.ID, true),
			HasPublicFeed:     !p.Optional,
			TotalCaptures:     len(captures),
			LastAlertTime:     lastAlertByID[p.ID],
			MissingRecoveries: missing,
		}
		pr.Coverage, pr.HasCoverage = hist.hist().Coverage(p.ID)
		pr.CoverageDropped = slices.Contains(hist.Dropped, p.ID)
		for _, c := range captures {
			if c.Time.After(pr.LastCaptureTime) {
				pr.LastCaptureTime = c.Time
			}
			if c.ParseErr != nil {
				pr.ParseErrors++
				continue
			}
			if c.Severity < providers.SevMajor {
				continue
			}
			f := Finding{Capture: c}
			switch {
			// The tolerance buffer matters here, not just below: a capture from
			// the SAME poll that produced alert-log's very first-ever line can
			// land a few milliseconds earlier (capture happens during Checker.
			// Check, before the caller records the alert — see provider.go), so
			// a bare Before(alertStart) would misclassify that genuine first
			// match as "predates the log" instead of Matched.
			case !alertStart.IsZero() && c.Time.Before(alertStart.Add(-tolerance)):
				f.Outcome = PreAlertlog
			default:
				iv, ok := findCovering(windows, c.Time, tolerance)
				switch {
				case !ok:
					f.Outcome = Uncovered
				case iv.Suppressed != "":
					f.Outcome = SuppressedOutcome
					f.Reason = iv.Suppressed
				default:
					f.Outcome = Matched
				}
			}
			pr.Findings = append(pr.Findings, f)
		}
		report.Providers = append(report.Providers, pr)
	}
	sort.SliceStable(report.Providers, func(i, j int) bool { return report.Providers[i].Name < report.Providers[j].Name })
	return report, nil
}

// boundOpenIntervals closes any still-open interval as of the first LATER
// capture that proves the incident actually cleared on the raw feed
// (severity dropped below Major), even though alert-log never recorded the
// recovery. Without this, an open-ended interval covers every subsequent
// capture forever (interval.covers treats a zero End as +infinity), which
// would silently mark a genuinely new, unrelated major incident as already
// "covered" by a stale window instead of flagging it. captures must be
// sorted chronologically (loadCaptures already returns them that way). An
// interval with no later clearing evidence is left open — it may genuinely
// still be ongoing, and there is no way to tell the difference from evidence
// alone.
func boundOpenIntervals(windows []interval, captures []Capture, tolerance time.Duration) ([]interval, []MissingRecovery) {
	out := make([]interval, len(windows))
	copy(out, windows)
	var missing []MissingRecovery
	// recordEnd is the newest moment we have any evidence for at all. Captures
	// are sorted chronologically by loadCaptures.
	recordEnd := time.Time{}
	if len(captures) > 0 {
		recordEnd = captures[len(captures)-1].Time
	}
	for i := range out {
		if !out[i].End.IsZero() {
			continue
		}
		cutoff := out[i].Start.Add(tolerance)
		cleared := false
		// lastSupport is the newest capture that still corroborates this window
		// being open: a major reading, close enough in time to the previous one
		// to be the same continuous episode.
		lastSupport := out[i].Start
		for _, c := range captures {
			if c.ParseErr != nil || !c.Time.After(cutoff) {
				continue
			}
			if c.Severity < providers.SevMajor {
				out[i].End = c.Time
				missing = append(missing, MissingRecovery{
					Kind: ClearedByCapture, Start: out[i].Start, ClearedAt: c.Time,
				})
				cleared = true
				break
			}
			// A major capture arriving after a long silence is NOT evidence that
			// this window stayed open through the silence — the app was almost
			// certainly closed, which is precisely why no recovery was ever
			// logged. Stop here and let the later capture be judged on its own.
			if c.Time.Sub(lastSupport) > openWindowHorizon {
				break
			}
			lastSupport = c.Time
		}
		if cleared {
			continue
		}
		// No clearing capture. Whether that means "still ongoing" or "the app was
		// closed when it cleared" cannot be settled from this window alone — but
		// it CAN be settled by whether the record continues past the point the
		// window stopped being corroborated.
		//
		// If it does, the window went stale and must be bounded, because
		// interval.covers treats a zero End as +infinity: one outage whose
		// recovery was never logged would otherwise certify EVERY later major
		// capture, for months, as already alerted — the tool reporting "all
		// clear" exactly when something was missed. Captures only exist for polls
		// that actually ran, so a major capture past the bound is a moment the
		// app WAS running and nothing alerted: a real finding, not something to
		// absorb.
		//
		// If the record does not continue past it, the outage is plausibly still
		// happening. Leave it open — there is nothing later for a stale window to
		// poison, and closing it would invent a recovery that may not exist.
		bound := lastSupport.Add(openWindowHorizon)
		if !recordEnd.IsZero() && recordEnd.After(bound) {
			out[i].End = bound
			// No clearing capture was ever seen: the window is closed by POLICY,
			// not by evidence. ClearedAt stays zero and Kind says so, because the
			// incident may well still be open.
			missing = append(missing, MissingRecovery{Kind: BoundedByHorizon, Start: out[i].Start})
		}
	}
	return out, missing
}

// intervalsFrom reconstructs outage windows from a provider's transitions
// (already in file order = chronological). A stray recovery with no
// preceding open (the window's true start fell outside alert-log's retained
// history) is skipped rather than fabricating a zero-length interval. A
// second consecutive open (e.g. the app restarted mid-outage and re-alerted)
// extends the existing window rather than starting a new one.
func intervalsFrom(ts []transition) []interval {
	var out []interval
	var cur *interval
	lastOpen := time.Time{}
	for _, t := range ts {
		switch {
		case t.Outage && cur == nil:
			cur = &interval{Start: t.Time, Suppressed: t.Suppressed}
			lastOpen = t.Time
		case t.Outage && t.Time.Sub(lastOpen) > openWindowHorizon:
			// Too far from the previous open to be the same episode. The app
			// holds outage state in memory only, so being closed across a
			// recovery emits open…open with no recovery between — and merging
			// those swallowed everything in the gap: the merged window has a
			// non-zero End, so it is never examined for a missing recovery, and
			// covers() marked every capture in between as already alerted.
			out = append(out, *cur) // the earlier window ends unrecovered
			cur = &interval{Start: t.Time, Suppressed: t.Suppressed}
			lastOpen = t.Time
		case t.Outage:
			// already open, and recent — the app restarted mid-outage and
			// re-alerted for the same episode. Extend rather than split.
			lastOpen = t.Time
		case !t.Outage && cur != nil:
			cur.End = t.Time
			out = append(out, *cur)
			cur = nil
		}
	}
	if cur != nil {
		out = append(out, *cur) // still open as of the log's end
	}
	return out
}

// findCovering returns the CLOSEST interval covering t within tolerance (the
// one needing the least tolerance-stretch), not merely the first one in the
// slice — tolerance windows around distinct, legitimately separate incidents
// can overlap (tolerance defaults to 3x the poll interval), and picking
// "whichever appears first" could silently attribute a capture to the wrong
// incident's suppression state or hide an adjacent real gap.
func findCovering(windows []interval, t time.Time, tolerance time.Duration) (interval, bool) {
	best := -1
	var bestDist time.Duration
	for i, w := range windows {
		if !w.covers(t, tolerance) {
			continue
		}
		if d := w.distance(t); best < 0 || d < bestDist {
			best, bestDist = i, d
		}
	}
	if best < 0 {
		return interval{}, false
	}
	return windows[best], true
}

// loadConfig reads dir/config.json directly (rather than calling
// config.Load, which always resolves the REAL os.UserConfigDir() regardless
// of the dir passed in — unusable when auditing a custom/test directory).
// Config's fields carry their own json tags, so decoding the raw file is
// equivalent to the app's own load path for the fields this package reads
// (Regions, Enabled, IntervalSeconds); a missing file returns config.Default().
func loadConfig(dir string) (config.Config, error) {
	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return config.Default(), nil
		}
		return config.Config{}, err
	}
	cfg := config.Default()
	if err := json.Unmarshal(data, &cfg); err != nil {
		return config.Config{}, err
	}
	return cfg, nil
}

// loadAlertLog reads every line of path into Entries sorted by time, and
// returns the earliest entry's time (zero if the file is absent/empty).
// Unparsable lines are skipped rather than failing the whole read — the audit
// is best-effort evidence, not a strict schema validator.
func loadAlertLog(path string) ([]alertlog.Entry, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, time.Time{}, nil
		}
		return nil, time.Time{}, err
	}
	defer f.Close()

	var entries []alertlog.Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var e alertlog.Entry
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		entries = append(entries, e)
	}
	if err := sc.Err(); err != nil {
		return nil, time.Time{}, err
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Time.Before(entries[j].Time) })
	var start time.Time
	if len(entries) > 0 {
		start = entries[0].Time
	}
	return entries, start, nil
}

// captureTime reads the absolute instant a capture was written from its
// filename.
//
// Two shapes exist. Current captures are UTC and carry a "Z" right after the
// timestamp ("20260801-155355Z-major.json"). Legacy captures, written before the
// zone bug was found, are local wall clock with no offset at all
// ("20260801-155355-major.json") and can only be re-derived in the local zone —
// which is exactly as wrong as it was when written, but no worse, and it is the
// only reading available. Anything that predates the fix therefore keeps its
// original ambiguity while everything new is exact.
func captureTime(name string) (time.Time, error) {
	if len(name) < len(captureTimeFormat) {
		return time.Time{}, fmt.Errorf("capture name %q is too short to carry a timestamp", name)
	}
	stamp := name[:len(captureTimeFormat)]
	if len(name) > len(captureTimeFormat) && name[len(captureTimeFormat)] == 'Z' {
		return time.Parse(captureTimeFormat, stamp)
	}
	return time.ParseInLocation(captureTimeFormat, stamp, time.Local)
}

// loadCaptures re-parses every feed-samples/<provider> file with the
// currently registered adapter for p.Kind, ignoring the directory entirely
// when it doesn't exist (a provider that has never captured anything).
// regions is the CURRENT config's regions-of-interest, applied via
// Result.SeverityInRegions exactly as live alerting applies it — an
// unfiltered (nil-interest) severity would flag a major incident confined to
// a region outside the user's configured interest as a false miss, since live
// alerting would correctly never have fired on it either.
func loadCaptures(dir string, p providers.Provider, regions []string) ([]Capture, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Capture
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		ts, err := captureTime(name)
		if err != nil {
			continue // unexpected filename shape; skip rather than guess
		}
		data, err := readCapture(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		c := Capture{Provider: p.ID, Path: filepath.Join(dir, name), Time: ts}
		// As of the capture's own time: an age-dependent rule (stale
		// demotion, the Statuspage corroboration window) must read the
		// capture as the live app read it, not as a months-old zombie.
		res, perr := providers.ParseFeedAt(p, data, ts)
		if perr != nil {
			c.ParseErr = perr
		} else {
			c.Severity = trueSeverity(res, regions)
			c.Summary = worstSummary(res, regions)
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, nil
}

// readCapture reads one archived feed payload, transparently decompressing a
// gzipped one. Captures are written gzipped (they are JSON, XML or, for a page
// Kind, HTML, and compress ~10:1, which is what lets the corpus have a size
// budget at all), but a corpus collected by an earlier build is plain — and
// that corpus is precisely the evidence this tool exists to replay, so it must
// keep reading it.
//
// The suffix is not trusted on its own: the gzip magic number is checked, so a
// file whose name lies is read as what it actually is rather than failing to
// parse for a reason nobody would guess from the error.
func readCapture(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) < 2 || data[0] != 0x1f || data[1] != 0x8b {
		return data, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", filepath.Base(path), err)
	}
	defer zr.Close()
	return io.ReadAll(zr)
}

// trueSeverity is the worst in-scope incident severity, falling back to the
// feed's page-level aggregate only when it lists no discrete incidents.
//
// This deliberately does NOT call Result.SeverityInRegions: that method's
// contract (provider.go) is "an empty interest set returns the global
// Severity unchanged" — a shortcut that's exactly right for its real callers
// (an unconfigured region list means don't filter), but wrong for THIS
// purpose, because "no region filter configured" is not the same question as
// "does this feed have per-incident detail". With an empty interest and a
// non-empty Incidents list, SeverityInRegions would return the page-level
// aggregate/indicator field — the very field FeedCapture's filename label
// (wrongly) uses, and the whole reason this package exists is that the
// aggregate and the worst incident's own impact frequently disagree. Mirrors
// internal/ui/regionmute.go's effectiveSeverity, minus the region-muting
// argument, which is a display/delivery concern orthogonal to "was this
// really a major incident".
func trueSeverity(res providers.Result, regions []string) providers.Severity {
	if len(res.Incidents) == 0 {
		return res.SeverityInRegions(regions)
	}
	worst := providers.SevNone
	for _, inc := range res.IncidentsInRegions(regions) {
		if inc.Severity > worst {
			worst = inc.Severity
		}
	}
	return worst
}

// worstSummary returns the worst-severity in-scope incident's own Summary,
// falling back to the page-level Result.Summary when the feed lists no
// discrete (in-scope) incidents (an aggregate-only adapter, or one whose
// incidents are all outside regions).
func worstSummary(res providers.Result, regions []string) string {
	worst := providers.SevNone
	summary := ""
	for _, inc := range res.IncidentsInRegions(regions) {
		if inc.Severity >= worst {
			worst = inc.Severity
			summary = inc.Summary
		}
	}
	if summary == "" {
		return res.Summary
	}
	return summary
}
