package ui

import (
	"testing"
	"time"

	"landesk/internal/config"
	"landesk/internal/discovery"
)

func TestPeerTrackerDeduplicatesSelfAndOfflineStates(t *testing.T) {
	cfg := &config.Config{
		DeviceID: "self-mac-01",
		Port:     7890,
	}
	// PC-A was previously connected on an old DHCP IP (.20) with remark "办公主机",
	// and PC-B ("家里电脑") is currently powered off (offline).
	cfg.RememberPeerWithID("win-pc-a", "192.168.8.20:7890", "DESKTOP-A", "pwA")
	cfg.SetPeerRemark("win-pc-a", "192.168.8.20:7890", "DESKTOP-A", "办公主机")
	cfg.RememberPeerWithID("win-pc-b", "192.168.8.88:7890", "DESKTOP-B", "pwB")
	cfg.SetPeerRemark("win-pc-b", "192.168.8.88:7890", "DESKTOP-B", "家里电脑")

	pt := NewPeerTracker()
	now := time.Now()

	// LAN discovery returns:
	// 1) Self (192.168.8.35) -> must be excluded!
	// 2) PC-A on new DHCP IP 192.168.8.47 AND a second NIC 172.20.10.5 -> must merge into ONE online row!
	pt.RecordBrowse([]discovery.Host{
		{DeviceID: "self-mac-01", Name: "My-Mac", Port: 7890, Addr: "192.168.8.35:7890"},
		{DeviceID: "win-pc-a", Name: "DESKTOP-A", Port: 7890, Addr: "192.168.8.47:7890"},
		{DeviceID: "win-pc-a", Name: "DESKTOP-A", Port: 7890, Addr: "172.20.10.5:7890"},
	}, now)

	rows := pt.BuildRows(cfg, []string{"192.168.8.35"}, nil, now)
	if len(rows) != 2 {
		t.Fatalf("expected exactly 2 remote devices (1 online + 1 offline), got %d: %+v", len(rows), rows)
	}

	// Row 0: online PC-A with remark + password preserved despite DHCP IP change.
	if !rows[0].Online || rows[0].DeviceID != "win-pc-a" || !rows[0].HasPassword {
		t.Fatalf("unexpected row 0: %+v", rows[0])
	}
	if rows[0].Title != "办公主机 (DESKTOP-A)" {
		t.Fatalf("unexpected row 0 title: %q", rows[0].Title)
	}

	// Row 1: offline PC-B marked Online=false.
	if rows[1].Online || rows[1].DeviceID != "win-pc-b" || rows[1].Title != "家里电脑 (DESKTOP-B)" {
		t.Fatalf("unexpected offline row 1: %+v", rows[1])
	}

	// Immediate MarkOffline on remote exit clears live status without waiting for OnlineGraceWindow.
	pt.RecordBrowse([]discovery.Host{
		{DeviceID: "win-pc-a", Name: "DESKTOP-A", Port: 7890, Addr: "192.168.8.47:7890"},
	}, now)
	pt.MarkOffline("win-pc-a", "192.168.8.47:7890")
	rowsImmediate := pt.BuildRows(cfg, []string{"192.168.8.35"}, nil, now)
	if len(rowsImmediate) != 2 || rowsImmediate[0].Online || rowsImmediate[1].Online {
		t.Fatalf("expected immediate offline after MarkOffline, got %+v", rowsImmediate)
	}

	// After OnlineGraceWindow expires with no further broadcasts, PC-A transitions to offline too.
	rowsLater := pt.BuildRows(cfg, []string{"192.168.8.35"}, nil, now.Add(OnlineGraceWindow+time.Second))
	if len(rowsLater) != 2 || rowsLater[0].Online || rowsLater[1].Online {
		t.Fatalf("expected all rows offline after grace window, got %+v", rowsLater)
	}
}
