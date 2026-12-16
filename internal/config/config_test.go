package config

import (
	"encoding/json"
	"testing"
)

func TestRememberAndLookupMultiplePeers(t *testing.T) {
	cfg := &Config{}
	cfg.RememberPeer("192.168.1.10", "Office-PC", "aaaa1111")
	cfg.RememberPeer("192.168.1.20:7890", "Gaming-PC", "bbbb2222")

	// Switching back to PC 1 retrieves PC 1's password; PC 2 keeps PC 2's password.
	if pw, ok := cfg.LookupPassword("192.168.1.10:7890", ""); !ok || pw != "aaaa1111" {
		t.Fatalf("PC1 lookup by addr: got (%q, %v), want aaaa1111", pw, ok)
	}
	if pw, ok := cfg.LookupPassword("192.168.1.10", ""); !ok || pw != "aaaa1111" {
		t.Fatalf("PC1 lookup by bare IP: got (%q, %v), want aaaa1111", pw, ok)
	}
	if pw, ok := cfg.LookupPassword("192.168.1.20", "Gaming-PC"); !ok || pw != "bbbb2222" {
		t.Fatalf("PC2 lookup: got (%q, %v), want bbbb2222", pw, ok)
	}
	// DHCP IP change fallback by computer name.
	if pw, ok := cfg.LookupPassword("192.168.1.99:7890", "Office-PC"); !ok || pw != "aaaa1111" {
		t.Fatalf("DHCP name fallback: got (%q, %v), want aaaa1111", pw, ok)
	}
	// Unknown third PC returns false so stale password is not reused.
	if pw, ok := cfg.LookupPassword("192.168.1.55", "New-PC"); ok {
		t.Fatalf("unknown PC should not match, got %q", pw)
	}

	// Updating PC 1 password replaces in-place without losing PC 2.
	cfg.RememberPeer("192.168.1.10:7890", "", "cccc3333")
	if pw, ok := cfg.LookupPassword("192.168.1.10", ""); !ok || pw != "cccc3333" {
		t.Fatalf("updated PC1 lookup: got (%q, %v), want cccc3333", pw, ok)
	}
	if len(cfg.SavedPeers) != 2 {
		t.Fatalf("expected 2 saved peers, got %d", len(cfg.SavedPeers))
	}
	if cfg.SavedPeers[0].Name != "Office-PC" {
		t.Fatalf("expected preserved peer name Office-PC, got %q", cfg.SavedPeers[0].Name)
	}
}

func TestAutoCheckUpdateDefaultsAndRoundTrip(t *testing.T) {
	var cfg Config
	if !cfg.AutoCheckUpdateEnabled() {
		t.Fatal("AutoCheckUpdateEnabled() = false when nil, want true")
	}

	cfg.SetAutoCheckUpdate(false)
	if cfg.AutoCheckUpdateEnabled() {
		t.Fatal("AutoCheckUpdateEnabled() = true after SetAutoCheckUpdate(false)")
	}
	cfg.SuppressUpdatePrompt = true
	cfg.MacPermEverGranted = true
	cfg.MacLastBinHash = "abc123"
	cfg.MacUpgradeNotifiedHash = "def456"

	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	var got Config
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if got.AutoCheckUpdateEnabled() {
		t.Fatal("round-tripped AutoCheckUpdateEnabled() = true, want false")
	}
	if !got.SuppressUpdatePrompt {
		t.Fatal("round-tripped SuppressUpdatePrompt = false, want true")
	}
	if !got.MacPermEverGranted || got.MacLastBinHash != "abc123" || got.MacUpgradeNotifiedHash != "def456" {
		t.Fatalf("mac permission fields lost on round-trip: %+v", got)
	}

	got.SetAutoCheckUpdate(true)
	if !got.AutoCheckUpdateEnabled() {
		t.Fatal("AutoCheckUpdateEnabled() = false after SetAutoCheckUpdate(true)")
	}
}
