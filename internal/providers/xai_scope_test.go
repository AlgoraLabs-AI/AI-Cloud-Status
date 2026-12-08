package providers

import (
	"slices"
	"testing"
)

// TestXAIFamily pins the family of every scope the SpaceXAI feed carried on
// 2026-12-07 (the bracketed prefixes, verbatim).
func TestXAIFamily(t *testing.T) {
	for scope, want := range map[string]string{
		"Grok Bot":                            "Grok Bot",
		"Grok Bot: Imagine":                   "Grok Bot",
		"Grok Build: Cloud Agents":            "Grok Build",
		"Grok Build: Desktop":                 "Grok Build",
		"Grok Build: Automations":             "Grok Build",
		"Grok Build: Terminal UI":             "Grok Build",
		"Grok Build: iOS":                     "Grok Build",
		"Grok Build: Review Agents":           "Grok Build",
		"Grok Build: Review Agents (Bugbot)":  "Grok Build",
		"Grok Build: cursor.com":              "Grok Build",
		"Grok Build: Dashboard":               "Grok Build",
		"Grok Build: Agent SDK":               "Grok Build",
		"Grok (Build)":                        "Grok Build",
		"Third-party Model Providers":         "Third-party Model Providers",
		"Origin":                              "Origin",
		"Grok: grok.com":                      "Grok Apps",
		"Grok: Voice":                         "Grok Apps",
		"Grok: iOS":                           "Grok Apps",
		"Grok: Android":                       "Grok Apps",
		"Grok: Imagine":                       "Grok Apps",
		"Grok API: Chat (Global, api.x.ai)":   "Grok API",
		"Grok API: Chat (US, us.api.x.ai)":    "Grok API",
		"Grok API: Chat":                      "Grok API",
		"Grok API: Voice":                     "Grok API",
		"Grok API: Imagine":                   "Grok API",
		"API (us-east-1.api.x.ai)":            "API", // the 2026-07 feed's shape
		"Grok (Web)":                          "Grok Apps",
	} {
		if got := xaiFamily(scope); got != want {
			t.Errorf("xaiFamily(%q) = %q, want %q", scope, got, want)
		}
	}
}

// TestDefaultMutedScopesAreRealFamilies: the seeded mutes are keyed by the
// family string the parser emits; a list entry no scope reduces to would
// silence nothing, and the products it meant to quiet would stay amber.
func TestDefaultMutedScopesAreRealFamilies(t *testing.T) {
	for _, s := range DefaultMutedScopes {
		if !xaiKnownFamilies[s] {
			t.Errorf("DefaultMutedScopes names %q, which is not a family the feed carries", s)
		}
		if xaiFamily(s) != s {
			t.Errorf("DefaultMutedScopes entry %q is not its own family (%q)", s, xaiFamily(s))
		}
	}
	for _, kept := range []string{"Grok API", xaiAppsFamily} {
		if slices.Contains(DefaultMutedScopes, kept) {
			t.Errorf("%q is muted by default; the API and the consumer apps must stay in scope", kept)
		}
	}
}

// TestXAIFamiliesDoNotMatchEachOther: scope mutes go through MatchRegion,
// which matches by substring both ways. A family whose name contains another's
// would be silenced with it: plain "Grok" was muted by the default "Grok
// Build" mute before the apps family was named "Grok Apps".
func TestXAIFamiliesDoNotMatchEachOther(t *testing.T) {
	for a := range xaiKnownFamilies {
		for b := range xaiKnownFamilies {
			if a != b && MatchRegion(a, []string{b}) {
				t.Errorf("muting %q would also mute %q", b, a)
			}
		}
	}
	for _, muted := range DefaultMutedScopes {
		for _, kept := range []string{"Grok API", xaiAppsFamily} {
			if MatchRegion(kept, []string{muted}) {
				t.Errorf("default mute %q silences %q", muted, kept)
			}
		}
	}
}

// TestProductScopeIgnoresGeographicInterest: a user who narrowed regions of
// interest to us-east must still see xAI's product-scoped incidents; only a
// mute removes them.
func TestProductScopeIgnoresGeographicInterest(t *testing.T) {
	interest := []string{"us-east"}
	product := Incident{Summary: "x", Regions: []string{"Grok API"}, ProductScope: true}
	geo := Incident{Summary: "y", Regions: []string{"eu-west-1"}}
	if !product.InScope(interest) {
		t.Error("a product-scoped incident was dropped by a geographic interest list")
	}
	if geo.InScope(interest) {
		t.Error("a geographic incident outside the interest list was kept")
	}
}
