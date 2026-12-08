# Changelog

All notable changes to AI Cloud Status are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/).

## [1.2.0] - 2026-12-07

Everything in this release comes from running 1.1.0 non-stop for seven weeks
and reading what it logged. Status pages changed under it, one provider went
blind, one kept a row red for days over an incident nobody was working, and on
an overloaded machine the app restarted itself in a loop. This release fixes
all of that, quiets the log, and ships on a patched toolchain.

### Highlights

- Mistral is monitored again.
- A stale "major" incident no longer keeps a provider red for days.
- xAI's non-API products (Grok Build, Grok Bot, Origin…) no longer keep the xAI
  row amber, and each product can be silenced on its own.
- The app no longer restarts itself in a loop when the machine is overloaded.
- Update checks work behind a shared or rate-limited IP.
- No known vulnerabilities in the shipped binary (`govulncheck`).

### Fixed

- **Mistral is readable again.** Mistral redesigned its status page on
  2026-10-20, and 1.1.0 has shown it as unreadable ever since. status.mistral.ai
  now publishes a standard Statuspage `summary.json` that is not behind the
  Cloudflare challenge, and Mistral is read from it: a structured feed instead
  of scraped HTML. The page reader stays only so the capture archive from before
  the change can still be replayed.
- **A stale, uncorroborated incident is no longer an outage.** Statuspage
  incidents carry an impact chosen when they are filed and rarely lowered.
  Anthropic filed "major" for an add-in missing for some users, while its own
  page and the affected component said minor, then left the incident untouched:
  the row stayed red, with an outage notification, for six days.
  - An incident keeps the impact it was filed with while it is being worked
    (updated in the last two hours) or while the page agrees with it.
  - After two hours with no update and no backing, it is rated at the page's
    level instead, never lower than degraded.
  - An affected component in a worse state than the impact raises it.
  - Replayed over seven weeks of captured feeds, the rule changes only quiet
    incidents. GitHub's real critical escalation, updated every few minutes and
    over within 3.5 hours, still alerts exactly as before.
  - When an outage ends this way, the notification says the incident is still
    open, now as degraded. It no longer says it was resolved.
- **No more restart loops on an overloaded machine.** The app watches its own
  window and restarts itself if the window stops responding. On a machine
  starved of CPU it did that five times in 50 minutes: each new copy took
  minutes to draw its window, was judged frozen while still starting, and was
  replaced by another slow start.
  - A starting copy is not judged until its window has drawn (up to 15 minutes).
  - Each restart in a row needs a freeze twice as long as the last before the
    next one (40 s, 80 s, 160 s, 320 s).
  - While the operating system is not giving the app CPU on time, a restart is
    postponed (up to 10 minutes), because a new copy would start into the same
    shortage.
  - When the restarts are used up, a notification says so and points to
    Restart in the tray menu. Before, this was only in the log.
- **Update checks get through.** GitHub allows 60 anonymous API requests an hour
  per IP, shared by everything behind the same router or VPN, and most of
  1.1.0's checks were refused with HTTP 403. A refused check now reads the latest
  version from the public release page. The download is still verified against
  the release's published checksums. A failed check is retried after 30 minutes
  instead of six hours.

### Added

- **xAI products as silenceable scopes.** status.x.ai is now "SpaceXAI System
  Status", and most of what it reports is not the Grok API: Grok Build
  (cursor.com, Bugbot, coding agents), Grok Bot, Origin and third-party model
  providers kept the xAI row amber nearly all the time.
  - Each xAI incident carries its product family as a chip, which you can
    deactivate exactly like a region.
  - Grok Build, Grok Bot, Origin and Third-party Model Providers start
    deactivated. This is applied once, and a family you reactivate stays active.
  - Grok API, Grok Apps (grok.com and the mobile apps) and any family xAI adds
    later stay visible. A new family is noted in the log the first time it
    appears.
  - A product is not a place, so your regions-of-interest list never hides a
    product scope.
- **Diagnostics when the window freezes.** A freeze, an hour of normal running
  and the end of startup each log the app's memory, goroutines, garbage
  collection, how late the OS is scheduling it, and the machine's free memory.
  A freeze also writes `watchdog-goroutines.txt` to the data folder, to attach
  to a bug report. It is counted as diagnostic data in Settings and removed by
  *Delete diagnostic data*.

### Changed

- **A much quieter log.** "provider degraded" was written on every poll and made
  up 71% of the log, which pushed everything else out of rotation within days.
  It is now written when a provider's state changes and once an hour while it
  holds, and "provider clear" marks the return to normal.
- **Toolchain and dependencies.**
  - Built with Go 1.27.4. Building from source needs Go 1.26 or newer, which
    `golang.org/x/image` requires.
  - golang.org/x/image, x/net, x/sys, x/text, goldmark and fyne.io/systray are
    updated. `govulncheck` reported vulnerabilities reachable from 1.1.0's
    build in the standard library's HTTP stack and in the image and markdown
    libraries; it reports none in this release's binary.

### Upgrading

Replace the binary, or accept the in-app update. Settings, history and mutes
carry over. On first launch xAI's Grok Build, Grok Bot, Origin and Third-party
Model Providers are deactivated once; reactivate any of them from its chip.

## [1.1.0] - 2026-10-12

### Added

- **Mistral is monitored again.** Its status page moved from Checkly to Rootly and
  exposes no API or RSS, so the page itself is now the feed: a Rootly adapter reads
  every service's status off the server-rendered HTML, folds the affected services
  into one incident titled with the page's own banner, and fails closed on anything
  it cannot read (no service rows, no banner, a truncated body) so a challenge page
  or an error page never reads as "operational".
- **Page providers are fetched as the document they are.** A provider whose feed is
  its status page's HTML is requested with the Fetch Metadata a top-level navigation
  carries, under the app's own User-Agent. That is what gets the request past the
  Cloudflare managed challenge in front of status.mistral.ai; nothing claims to be
  a browser.
- **A Cloudflare challenge is named as one.** A feed that answers with a Cloudflare
  challenge is reported in the row as such, in all ten languages, instead of as
  "HTTP 200" or "HTTP 403"; the log says `reason=challenged`. On an optional
  provider the challenge is retried on a fresh connection and, if it persists,
  filed as "no public feed" rather than as an outage.
- **The capture archive stays readable across a feed change.** An archived capture
  recorded under a provider's previous feed is read by the adapter of its time, so
  the alert audit no longer reports a changed feed as a broken parser.

### Changed

- A page provider's capture is archived as `.html.gz`; feed captures keep the
  `.json.gz` name. The archive's readers key on the timestamp and the gzip magic,
  never on the suffix.
- The capture archive deduplicates a page by what the parser read from it, so an
  open incident on a page that mints fresh tokens on every response is archived once
  per state, not once per poll.
- The coverage record is keyed on the polling round rather than on the wall clock:
  one failure per round, a manual retry filed exactly like a scheduled poll, a stale
  retry counted as an attempt only, and a poll through a dead link counted as blind
  rather than as the provider's fault.
- Quit drains the polls in flight before the shutdown save, and the main menu's
  Quit on macOS runs the same shutdown save as the tray's.
- An unreadable `history.json` degrades the alert audit's two sections instead of
  aborting the run; only a corrupt file is set aside, an intact-but-unreadable one is
  left in place and the run simply does not save.

### Fixed

- The replay tests over the real capture archive read every capture raw while the
  archive is gzipped, so they proved nothing; they decompress on the gzip magic now,
  label compound extensions correctly, include the "none" captures that list
  incidents, and report an unreadable file instead of skipping it in silence.
- A failure class with no coverage outcome can no longer fall through to
  "transport" unnoticed: the outcome table is held to the classifier's own bound.

## [1.0.0] - 2026-08-15

First release: a tray app that polls the public status feeds of AI and cloud
providers, with per-region incident scoping, custom URL checks, an offline
detector, desktop notifications, a feed-capture archive and an alert audit tool.
