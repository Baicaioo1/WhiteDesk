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

func TestWindowMemoryAndPresets(t *testing.T) {
	var cfg Config
	cfg.RememberPeerWithID("dev-1", "192.168.1.10:7890", "Mac-Mini", "pw1")
	cfg.RememberPeerWithID("dev-2", "192.168.1.20:7890", "Work-PC", "pw2")

	b1 := WindowBounds{X: 120, Y: 80, W: 1440, H: 900, Valid: true}
	cfg.SaveViewerWindow("dev-1", "192.168.1.10:7890", "Mac-Mini", b1)
	if got, ok := cfg.LookupViewerWindow("dev-1", "192.168.1.10:7890", "Mac-Mini"); !ok || got != b1 {
		t.Fatalf("per-peer lookup got (%+v, %v), want %+v", got, ok, b1)
	}
	// Unknown peer falls back to global ViewerWin.
	if got, ok := cfg.LookupViewerWindow("dev-9", "192.168.1.99:7890", "Other"); !ok || got != b1 {
		t.Fatalf("global fallback got (%+v, %v), want %+v", got, ok, b1)
	}
	// Re-remembering peer preserves saved Window bounds.
	cfg.RememberPeerWithID("dev-1", "192.168.1.11:7890", "Mac-Mini", "pw1-new")
	if got, ok := cfg.LookupViewerWindow("dev-1", "192.168.1.11:7890", "Mac-Mini"); !ok || got != b1 {
		t.Fatalf("window lost after RememberPeerWithID: got (%+v, %v)", got, ok)
	}

	if got := NormalizeViewerPreset("bogus"); got != PresetRemember {
		t.Fatalf("NormalizeViewerPreset(bogus) = %q, want %q", got, PresetRemember)
	}
	if w, h, ok := PresetVideoSize(Preset1600, 1920, 1080, 1); !ok || w != 1600 || h != 900 {
		t.Fatalf("Preset1600 got (%d,%d,%v)", w, h, ok)
	}
	if w, h, ok := PresetVideoSize(PresetNative, 2560, 1440, 2.0); !ok || w != 1280 || h != 720 {
		t.Fatalf("Retina 1:1 got (%d,%d,%v), want (1280,720,true)", w, h, ok)
	}

	screens := []ScreenRect{{X: 0, Y: 0, W: 1920, H: 1080}}
	// Unplugged external monitor (off-screen) recenters cleanly.
	off := ClampWindowBounds(WindowBounds{X: 3000, Y: 200, W: 1280, H: 720, Valid: true}, screens, 400, 280)
	if off.X < 0 || off.Y < 0 || off.X+off.W > 1920 || off.Y+off.H > 1080 {
		t.Fatalf("offscreen clamp invalid: %+v", off)
	}
	// Oversized window clamps to screen bounds.
	big := ClampWindowBounds(WindowBounds{X: -50, Y: -20, W: 3000, H: 2000, Valid: true}, screens, 400, 280)
	if big.X != 0 || big.Y != 0 || big.W != 1920 || big.H != 1080 {
		t.Fatalf("oversized clamp got %+v", big)
	}

	cfg.LauncherWin = WindowBounds{X: 300, Y: 180, W: 600, H: 656, Valid: true}
	cfg.ViewerPreset = Preset720p
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var rt Config
	if err := json.Unmarshal(raw, &rt); err != nil {
		t.Fatal(err)
	}
	if rt.LauncherWin != cfg.LauncherWin || rt.ViewerPreset != Preset720p {
		t.Fatalf("round-trip lost window config: %+v", rt)
	}
}

func TestSharedConfigCopyStripsPeerSecrets(t *testing.T) {
	cfg := Config{
		DeviceID:     "dev-host",
		Password:     "host-pass",
		Port:         7890,
		HostEnabled:  true,
		LastHost:     "192.168.1.10:7890",
		LastPassword: "remote-secret-password",
		SavedPeers: []SavedPeer{
			{DeviceID: "peer-1", Addr: "192.168.1.10:7890", Password: "remote-secret-password"},
		},
	}
	shared := cfg.sharedConfigCopy()
	if shared.LastHost != "" || shared.LastPassword != "" || len(shared.SavedPeers) != 0 {
		t.Fatalf("sharedConfigCopy leaked peer credentials: %+v", shared)
	}
	if shared.Password != "host-pass" || shared.DeviceID != "dev-host" || !shared.HostEnabled {
		t.Fatalf("sharedConfigCopy dropped host settings: %+v", shared)
	}
	// Original struct must remain intact for UserDir persistence.
	if cfg.LastPassword != "remote-secret-password" || len(cfg.SavedPeers) != 1 {
		t.Fatalf("sharedConfigCopy mutated source config: %+v", cfg)
	}
}
