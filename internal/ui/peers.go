package ui

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"landesk/internal/config"
	"landesk/internal/discovery"
)

// OnlineGraceWindow keeps a discovered device marked online across brief UDP jitter.
const OnlineGraceWindow = 8 * time.Second

// PeerRow represents one deduplicated remote computer in the launcher device list.
type PeerRow struct {
	DeviceID    string
	Addr        string
	RawName     string
	Remark      string
	Title       string
	Online      bool
	Controlling bool
	HasPassword bool
}

type seenHost struct {
	host   discovery.Host
	seenAt time.Time
}

// PeerTracker deduplicates LAN-discovered hosts against SavedPeers, filters out
// the local machine itself, and tracks online/offline state consistently across
// Windows and macOS.
type PeerTracker struct {
	mu   sync.Mutex
	seen map[string]seenHost
}

// NewPeerTracker creates an initialized PeerTracker.
func NewPeerTracker() *PeerTracker {
	return &PeerTracker{seen: make(map[string]seenHost)}
}

func splitAddrHostPort(addr string) (string, int) {
	norm := config.NormalizePeerAddr(addr)
	h, pStr, err := net.SplitHostPort(norm)
	if err != nil {
		return strings.TrimSpace(addr), config.DefaultPort
	}
	p, _ := strconv.Atoi(pStr)
	if p <= 0 {
		p = config.DefaultPort
	}
	return h, p
}

func peerKey(deviceID, addr string) string {
	if id := strings.TrimSpace(deviceID); id != "" {
		return "id:" + strings.ToLower(id)
	}
	return "addr:" + strings.ToLower(config.NormalizePeerAddr(addr))
}

// RecordBrowse updates the live UDP discovery cache at timestamp now.
func (pt *PeerTracker) RecordBrowse(live []discovery.Host, now time.Time) {
	pt.mu.Lock()
	defer pt.mu.Unlock()
	if pt.seen == nil {
		pt.seen = make(map[string]seenHost)
	}
	for _, h := range live {
		h.Addr = config.NormalizePeerAddr(h.Addr)
		if h.Addr == "" {
			continue
		}
		k := peerKey(h.DeviceID, h.Addr)
		// Also clear any legacy addr-only key for the same IP if we now know its DeviceID.
		if h.DeviceID != "" {
			delete(pt.seen, "addr:"+strings.ToLower(h.Addr))
		}
		pt.seen[k] = seenHost{host: h, seenAt: now}
	}
	for k, sh := range pt.seen {
		if now.Sub(sh.seenAt) > OnlineGraceWindow {
			delete(pt.seen, k)
		}
	}
}

// MarkOffline immediately removes a device from the live discovery cache when
// its remote session exits so the launcher list switches to gray offline right away.
func (pt *PeerTracker) MarkOffline(deviceID, addr string) {
	pt.mu.Lock()
	defer pt.mu.Unlock()
	if pt.seen == nil {
		return
	}
	norm := strings.ToLower(config.NormalizePeerAddr(addr))
	ip, _ := splitAddrHostPort(norm)
	for k, sh := range pt.seen {
		if deviceID != "" && sh.host.DeviceID != "" && strings.EqualFold(deviceID, sh.host.DeviceID) {
			delete(pt.seen, k)
			continue
		}
		if norm != "" && strings.EqualFold(sh.host.Addr, norm) {
			delete(pt.seen, k)
			continue
		}
		shIP, _ := splitAddrHostPort(sh.host.Addr)
		if ip != "" && strings.EqualFold(shIP, ip) {
			delete(pt.seen, k)
		}
	}
}

// BuildRows returns the deduplicated, self-filtered, sorted list of remote devices.
func (pt *PeerTracker) BuildRows(cfg *config.Config, localIPs []string, activeAddrs map[string]bool, now time.Time) []PeerRow {
	localSet := make(map[string]bool, len(localIPs))
	for _, ip := range localIPs {
		localSet[strings.TrimSpace(ip)] = true
	}
	isSelf := func(devID, addr string) bool {
		if cfg.DeviceID != "" && devID != "" && strings.EqualFold(cfg.DeviceID, devID) {
			return true
		}
		ip, port := splitAddrHostPort(addr)
		isOwnPort := port == cfg.Port || cfg.Port == 0 || (port >= 7890 && port <= 7899) || (port >= 17890 && port <= 17892)
		if localSet[ip] && isOwnPort {
			return true
		}
		return false
	}
	isControlling := func(addr string) bool {
		if len(activeAddrs) == 0 {
			return false
		}
		norm := strings.ToLower(config.NormalizePeerAddr(addr))
		ip, _ := splitAddrHostPort(norm)
		return activeAddrs[norm] || activeAddrs[strings.ToLower(ip)]
	}

	pt.mu.Lock()
	liveList := make([]discovery.Host, 0, len(pt.seen))
	for k, sh := range pt.seen {
		if now.Sub(sh.seenAt) > OnlineGraceWindow {
			delete(pt.seen, k)
			continue
		}
		liveList = append(liveList, sh.host)
	}
	pt.mu.Unlock()

	sort.Slice(liveList, func(i, j int) bool { return liveList[i].Addr < liveList[j].Addr })

	var rows []PeerRow
	matchesExisting := func(devID, normAddr, ipOnly, rawName string) int {
		for i := range rows {
			r := &rows[i]
			if devID != "" && r.DeviceID != "" {
				if strings.EqualFold(devID, r.DeviceID) {
					return i
				}
				continue
			}
			if normAddr != "" && strings.EqualFold(r.Addr, normAddr) {
				return i
			}
			rIP, _ := splitAddrHostPort(r.Addr)
			if ipOnly != "" && strings.EqualFold(rIP, ipOnly) {
				return i
			}
			if devID == "" && r.DeviceID == "" && rawName != "" && r.RawName != "" && strings.EqualFold(r.RawName, rawName) {
				return i
			}
		}
		return -1
	}

	// 1. Live discovered remote hosts (online = true).
	for _, h := range liveList {
		norm := config.NormalizePeerAddr(h.Addr)
		if norm == "" || isSelf(h.DeviceID, norm) {
			continue
		}
		ip, _ := splitAddrHostPort(norm)
		if idx := matchesExisting(h.DeviceID, norm, ip, h.Name); idx >= 0 {
			if rows[idx].DeviceID == "" && h.DeviceID != "" {
				rows[idx].DeviceID = h.DeviceID
			}
			if rows[idx].RawName == "" && h.Name != "" {
				rows[idx].RawName = h.Name
			}
			continue
		}
		_, hasPw := cfg.LookupPasswordWithID(h.DeviceID, norm, h.Name)
		rem := cfg.LookupRemark(h.DeviceID, norm, h.Name)
		rows = append(rows, PeerRow{
			DeviceID:    h.DeviceID,
			Addr:        norm,
			RawName:     strings.TrimSpace(h.Name),
			Remark:      rem,
			Online:      true,
			Controlling: isControlling(norm),
			HasPassword: hasPw,
		})
	}

	// 2. Saved peers from config (merged into live row if online, or added as gray offline row).
	for _, sp := range cfg.SavedPeers {
		norm := config.NormalizePeerAddr(sp.Addr)
		if norm == "" || isSelf(sp.DeviceID, norm) {
			continue
		}
		ip, _ := splitAddrHostPort(norm)
		if idx := matchesExisting(sp.DeviceID, norm, ip, sp.Name); idx >= 0 {
			if rows[idx].DeviceID == "" && sp.DeviceID != "" {
				rows[idx].DeviceID = sp.DeviceID
			}
			if rows[idx].RawName == "" && sp.Name != "" {
				rows[idx].RawName = sp.Name
			}
			if rows[idx].Remark == "" && sp.Remark != "" {
				rows[idx].Remark = sp.Remark
			}
			if sp.Password != "" {
				rows[idx].HasPassword = true
			}
			continue
		}
		ctrl := isControlling(norm)
		rows = append(rows, PeerRow{
			DeviceID:    sp.DeviceID,
			Addr:        norm,
			RawName:     strings.TrimSpace(sp.Name),
			Remark:      strings.TrimSpace(sp.Remark),
			Online:      ctrl, // offline unless an active control session is open right now
			Controlling: ctrl,
			HasPassword: sp.Password != "",
		})
	}

	// Format final display titles and sort: Controlling -> Online -> Offline.
	for i := range rows {
		r := &rows[i]
		ip, _ := splitAddrHostPort(r.Addr)
		raw := r.RawName
		if raw == "" {
			raw = ip
		}
		if r.Remark != "" {
			if raw != "" && !strings.EqualFold(r.Remark, raw) && raw != ip {
				r.Title = fmt.Sprintf("%s (%s)", r.Remark, raw)
			} else {
				r.Title = r.Remark
			}
		} else {
			r.Title = raw
		}
	}

	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Controlling != rows[j].Controlling {
			return rows[i].Controlling
		}
		if rows[i].Online != rows[j].Online {
			return rows[i].Online
		}
		return false
	})
	return rows
}
