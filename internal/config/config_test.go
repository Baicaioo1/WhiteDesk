package config

import "testing"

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
