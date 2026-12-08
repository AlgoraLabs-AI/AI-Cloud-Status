package providers

// init self-registers Mistral, read from its status page's Statuspage-compatible
// summary.json.
//
// status.mistral.ai is still a Rootly page, but Rootly redesigned it around
// 2026-10-17: the service list heading, the <details> rows and the banner span
// the HTML adapter anchored on are all gone, so every poll from 2026-10-20 on
// failed closed with "page carries no service list heading" and Mistral was
// blind for seven weeks. The same redesign added /api/v2/summary.json, which
// answers the Atlassian Statuspage shape (status.indicator, components,
// incidents) — measured on 2026-12-07 with an API-shaped request (JSON Accept,
// no Fetch Metadata): 5 of 5 answered 200, none challenged.
//
// The HTML page is 2.2 MB a poll; the summary is under 1 KB compressed.
//
// Optional stays: the Cloudflare challenge in front of this host has been
// tightened before, and a challenged or missing feed must read "feed
// unavailable", not an outage. Every earlier Mistral capture (Checkly JSON,
// Rootly HTML) is still read by the adapter of its time: see checkly.go and
// rootly.go, which register themselves as Mistral's legacy readers.
func init() {
	Register(Provider{
		ID: "mistral", Name: "Mistral", Category: CategoryAI, Kind: KindStatuspage,
		URL:      "https://status.mistral.ai/api/v2/summary.json",
		Optional: true,
	})
}
