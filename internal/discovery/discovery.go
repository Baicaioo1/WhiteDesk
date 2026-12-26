// Package discovery finds WhiteDesk hosts on the LAN with UDP broadcast.
package discovery

import (
	"context"
	"encoding/json"
	"net"
	"sort"
	"strconv"
	"time"
)

// Port is the UDP discovery port.
const Port = 7891

var (
	query       = []byte("WHITEDESK-DISCOVER-1")
	legacyQuery = []byte("LANDESK-DISCOVER-1")
	reply       = "WHITEDESK-HERE-1"
	legacyReply = "LANDESK-HERE-1"
)

// Host is a discovered host.
type Host struct {
	DeviceID string `json:"id,omitempty"`
	Name     string `json:"name"`
	Port     int    `json:"port"`
	Addr     string `json:"-"` // ip:port
}

type replyMsg struct {
	Magic string `json:"magic"`
	Host
}

// Respond answers discovery queries until ctx is cancelled.
func Respond(ctx context.Context, name string, tcpPort int) error {
	return RespondWithID(ctx, "", name, tcpPort)
}

// RespondWithID answers discovery queries advertising a stable unique DeviceID
// so multi-NIC machines never show up as duplicate entries.
func RespondWithID(ctx context.Context, deviceID, name string, tcpPort int) error {
	var pc *net.UDPConn
	var err error
	for i := 0; i < 12; i++ {
		pc, err = net.ListenUDP("udp4", &net.UDPAddr{Port: Port})
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err != nil {
		return err
	}
	go func() { <-ctx.Done(); pc.Close() }()
	resp, _ := json.Marshal(replyMsg{Magic: reply, Host: Host{DeviceID: deviceID, Name: name, Port: tcpPort}})
	buf := make([]byte, 512)
	for {
		n, addr, err := pc.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		if string(buf[:n]) == string(query) || string(buf[:n]) == string(legacyQuery) {
			pc.WriteToUDP(resp, addr)
		}
	}
}

func broadcastAddrs() []net.IP {
	out := []net.IP{net.IPv4bcast}
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			if ip4 == nil || len(ipn.Mask) != 4 {
				continue
			}
			b := make(net.IP, 4)
			for i := range b {
				b[i] = ip4[i] | ^ipn.Mask[i]
			}
			out = append(out, b)
		}
	}
	return out
}

// Browse broadcasts a query and collects replies for the given duration.
func Browse(wait time.Duration) ([]Host, error) {
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return nil, err
	}
	defer pc.Close()
	for _, ip := range broadcastAddrs() {
		pc.WriteToUDP(query, &net.UDPAddr{IP: ip, Port: Port})
	}
	localIPs := LocalIPv4()
	sameSubnet := func(cand string) bool {
		ip := net.ParseIP(cand).To4()
		if ip == nil {
			return false
		}
		for _, lipStr := range localIPs {
			lip := net.ParseIP(lipStr).To4()
			if lip != nil && lip[0] == ip[0] && lip[1] == ip[1] && lip[2] == ip[2] {
				return true
			}
		}
		return false
	}

	pc.SetReadDeadline(time.Now().Add(wait))
	found := map[string]Host{}
	buf := make([]byte, 1024)
	for {
		n, addr, err := pc.ReadFromUDP(buf)
		if err != nil {
			break
		}
		var m replyMsg
		if json.Unmarshal(buf[:n], &m) != nil || (m.Magic != reply && m.Magic != legacyReply) {
			continue
		}
		h := m.Host
		ipStr := addr.IP.String()
		h.Addr = net.JoinHostPort(ipStr, strconv.Itoa(h.Port))
		key := h.Addr
		if h.DeviceID != "" {
			key = "id:" + h.DeviceID
		}
		if prev, exists := found[key]; exists {
			prevIP, _, _ := net.SplitHostPort(prev.Addr)
			// Never let a later reply from a different IP hijack an existing same-subnet DeviceID.
			if sameSubnet(prevIP) && prevIP != ipStr {
				continue
			}
			if sameSubnet(prevIP) && !sameSubnet(ipStr) {
				continue
			}
		}
		found[key] = h
	}
	out := make([]Host, 0, len(found))
	for _, h := range found {
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Addr < out[j].Addr })
	return out, nil
}

// LocalIPv4 returns the machine's non-loopback IPv4 addresses.
func LocalIPv4() []string {
	var out []string
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if ip4 := ipn.IP.To4(); ip4 != nil && !ip4.IsLinkLocalUnicast() {
					out = append(out, ip4.String())
				}
			}
		}
	}
	return out
}
