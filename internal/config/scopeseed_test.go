package config

import (
	"path/filepath"
	"testing"
)

func TestSeedScopeMutesOnceAndRespectsTheUser(t *testing.T) {
	c := Default()
	c.SetRegionMuteUntil("Origin", 12345) // a timed mute the user chose
	if !c.SeedScopeMutes([]string{"Grok Build", "Origin"}) {
		t.Fatal("first seed reported no change")
	}
	if got := c.RegionMutedUntil["Grok Build"]; got != RegionMuteForever {
		t.Errorf("seeded scope = %d, want RegionMuteForever", got)
	}
	if got := c.RegionMutedUntil["Origin"]; got != 12345 {
		t.Errorf("user's own timed mute was overwritten: %d", got)
	}

	// The user reactivates Grok Build; the next launch must not silence it again.
	c.ClearRegionMute("Grok Build")
	if c.SeedScopeMutes([]string{"Grok Build", "Origin"}) {
		t.Error("a second seed reported a change")
	}
	if _, ok := c.RegionMutedUntil["Grok Build"]; ok {
		t.Error("a scope the user reactivated was muted again")
	}
}

// TestScopeMutesSeededSurvivesARoundTrip: the flag is what remembers the seed,
// so it must persist.
func TestScopeMutesSeededSurvivesARoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	c := Default()
	c.SeedScopeMutes([]string{"Grok Bot"})
	if err := saveTo(path, c); err != nil {
		t.Fatal(err)
	}
	got, err := loadFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.ScopeMutesSeeded || got.RegionMutedUntil["Grok Bot"] != RegionMuteForever {
		t.Errorf("reloaded config = seeded %v, Grok Bot %d; want seeded and muted forever",
			got.ScopeMutesSeeded, got.RegionMutedUntil["Grok Bot"])
	}
}
