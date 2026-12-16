// Package config stores user settings in %ProgramData%\WhiteDesk\config.json
// and %APPDATA%\WhiteDesk\config.json.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// DefaultPort is the TCP port of the host service.
const DefaultPort = 7890

// Config holds persistent settings shared between the UI and SYSTEM service.
type Config struct {
	DeviceID               string      `json:"deviceId,omitempty"`
	DeviceName             string      `json:"deviceName,omitempty"`
	Password               string      `json:"password"`
	Port                   int         `json:"port"`
	InboxDir               string      `json:"inboxDir"`
	HostEnabled            bool        `json:"hostEnabled"`
	AutoFileLimitMB        int         `json:"autoFileLimitMB"` // clipboard files above this need confirmation
	Mode                   int         `json:"mode"`
	FPS                    int         `json:"fps"`
	StreamVer              int         `json:"streamVer,omitempty"`
	LastHost               string      `json:"lastHost"`
	LastPassword           string      `json:"lastPassword"`
	SavedPeers             []SavedPeer `json:"savedPeers,omitempty"`
	MacCmdMode             int         `json:"macCmdMode,omitempty"`  // 0=Auto(Win->Ctrl,Mac->Cmd), 1=Ctrl, 2=Win/Cmd
	WinCtrlMode            int         `json:"winCtrlMode,omitempty"` // 0=Auto(Mac->Cmd,Win->Ctrl), 1=Always Ctrl
	MacPermAsked           bool        `json:"macPermAsked,omitempty"`
	MacPermEverGranted     bool        `json:"macPermEverGranted,omitempty"`
	MacLastBinHash         string      `json:"macLastBinHash,omitempty"`
	MacUpgradeNotifiedHash string      `json:"macUpgradeNotifiedHash,omitempty"`
	AutoCheckUpdate        *bool       `json:"autoCheckUpdate,omitempty"`      // nil defaults to true
	SuppressUpdatePrompt   bool        `json:"suppressUpdatePrompt,omitempty"` // silences automatic startup popups

	path string
}

// SavedPeer remembers a remote computer's identity, custom remark, and password.
type SavedPeer struct {
	DeviceID  string `json:"id,omitempty"`
	Addr      string `json:"addr"`
	Name      string `json:"name,omitempty"`
	Remark    string `json:"remark,omitempty"`
	Password  string `json:"password,omitempty"`
	UpdatedAt int64  `json:"updatedAt"`
}

// DaemonState is written periodically by the background SYSTEM host agent so
// the user-session UI and tray icon can display live connection status & logs.
type DaemonState struct {
	PID         int      `json:"pid"`
	UpdatedAt   int64    `json:"updatedAt"`
	Running     bool     `json:"running"`
	System      bool     `json:"system"`
	Clients     int      `json:"clients"`
	Controllers []string `json:"controllers,omitempty"`
	Port        int      `json:"port"`
	Logs        []string `json:"logs,omitempty"`
}

// SharedDir returns the machine-wide directory (%ProgramData%\WhiteDesk) shared
// between the SYSTEM service and interactive user sessions.
func SharedDir() string {
	if runtime.GOOS == "windows" {
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		return filepath.Join(pd, "WhiteDesk")
	}
	return UserDir()
}

// UserDir returns the per-user settings directory (%APPDATA%\WhiteDesk).
func UserDir() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "WhiteDesk")
}

func legacySharedDir() string {
	pd := os.Getenv("ProgramData")
	if pd == "" {
		pd = `C:\ProgramData`
	}
	return filepath.Join(pd, "LanDesk")
}

func legacyUserDir() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "LanDesk")
}

func isSystemProfile(p string) bool {
	lp := strings.ToLower(p)
	return strings.Contains(lp, `\system32\config\systemprofile`) || strings.Contains(lp, `\syswow64\config\systemprofile`)
}

// Dir returns the active settings directory, preferring SharedDir when present
// or when running under the Windows LocalSystem account.
func Dir() string {
	ud := UserDir()
	if runtime.GOOS == "windows" {
		sd := SharedDir()
		if isSystemProfile(ud) {
			return sd
		}
		if _, err := os.Stat(filepath.Join(sd, "config.json")); err == nil {
			return sd
		}
	}
	return ud
}

// TempDir returns the directory for clipboard transfers.
func TempDir() string {
	if runtime.GOOS == "windows" && isSystemProfile(UserDir()) {
		return filepath.Join(SharedDir(), "temp")
	}
	return filepath.Join(os.TempDir(), "WhiteDesk")
}

// RandomPassword creates an 8 character password without ambiguous chars.
func RandomPassword() string {
	const chars = "abcdefghjkmnpqrstuvwxyz23456789"
	b := make([]byte, 8)
	rand.Read(b)
	for i := range b {
		b[i] = chars[int(b[i])%len(chars)]
	}
	return string(b)
}

// Load reads the config, preferring SharedDir on Windows so the UI and SYSTEM
// service always share the exact same password, port, and inbox folder.
func Load() *Config {
	sharedPath := filepath.Join(SharedDir(), "config.json")
	userPath := filepath.Join(UserDir(), "config.json")

	c := &Config{HostEnabled: true, path: userPath}
	loadedShared := false
	loadedAny := false
	if runtime.GOOS == "windows" {
		if b, err := os.ReadFile(sharedPath); err == nil {
			if json.Unmarshal(b, c) == nil {
				c.path = sharedPath
				loadedShared = true
				loadedAny = true
			}
		}
	}
	if !loadedShared {
		if b, err := os.ReadFile(userPath); err == nil && json.Unmarshal(b, c) == nil {
			loadedAny = true
		}
		if runtime.GOOS == "windows" && isSystemProfile(userPath) {
			c.path = sharedPath
		}
	}

	changed := false
	// Seamless one-time migration from legacy LanDesk config if WhiteDesk config doesn't exist yet.
	if !loadedAny && runtime.GOOS == "windows" {
		for _, leg := range []string{
			filepath.Join(legacySharedDir(), "config.json"),
			filepath.Join(legacyUserDir(), "config.json"),
		} {
			if b, err := os.ReadFile(leg); err == nil && json.Unmarshal(b, c) == nil {
				if strings.HasSuffix(strings.ToLower(c.InboxDir), `\downloads\landesk`) {
					c.InboxDir = c.InboxDir[:len(c.InboxDir)-len("LanDesk")] + "WhiteDesk"
				}
				changed = true
				break
			}
		}
	}

	if loadedShared && !isSystemProfile(userPath) {
		// Preserve user's recent connection history if stored in per-user config.
		var uc Config
		if b, err := os.ReadFile(userPath); err == nil && json.Unmarshal(b, &uc) == nil {
			if c.LastHost == "" && uc.LastHost != "" {
				c.LastHost = uc.LastHost
			}
			if c.LastPassword == "" && uc.LastPassword != "" {
				c.LastPassword = uc.LastPassword
			}
			if len(c.SavedPeers) == 0 && len(uc.SavedPeers) > 0 {
				c.SavedPeers = uc.SavedPeers
			}
			if c.DeviceName == "" && uc.DeviceName != "" {
				c.DeviceName = uc.DeviceName
			}
			if c.DeviceID == "" && uc.DeviceID != "" {
				c.DeviceID = uc.DeviceID
			}
			if (c.InboxDir == "" || isSystemProfile(c.InboxDir)) && uc.InboxDir != "" && !isSystemProfile(uc.InboxDir) {
				c.InboxDir = uc.InboxDir
			}
			if c.AutoCheckUpdate == nil && uc.AutoCheckUpdate != nil {
				v := *uc.AutoCheckUpdate
				c.AutoCheckUpdate = &v
			}
			if !c.SuppressUpdatePrompt && uc.SuppressUpdatePrompt {
				c.SuppressUpdatePrompt = true
			}
		}
	}

	if c.DeviceID == "" {
		rb := make([]byte, 6)
		rand.Read(rb)
		c.DeviceID = hex.EncodeToString(rb)
		changed = true
	}
	if c.Password == "" {
		c.Password = RandomPassword()
		changed = true
	}
	if c.Port == 0 {
		c.Port = DefaultPort
	}
	if c.InboxDir == "" || (!isSystemProfile(userPath) && isSystemProfile(c.InboxDir)) {
		home, _ := os.UserHomeDir()
		if home != "" && !isSystemProfile(home) {
			c.InboxDir = filepath.Join(home, "Downloads", "WhiteDesk")
		} else {
			c.InboxDir = filepath.Join(SharedDir(), "Inbox")
		}
		changed = true
	}
	if c.AutoFileLimitMB == 0 {
		c.AutoFileLimitMB = 2048
	}
	if c.FPS == 0 || c.StreamVer < 3 {
		c.FPS = 120
		c.StreamVer = 3
		changed = true
	}
	// Migrate legacy single LastHost/LastPassword into SavedPeers automatically.
	if c.LastHost != "" && c.LastPassword != "" && len(c.SavedPeers) == 0 {
		c.SavedPeers = []SavedPeer{{
			Addr:      NormalizePeerAddr(c.LastHost),
			Password:  c.LastPassword,
			UpdatedAt: time.Now().Unix(),
		}}
		changed = true
	}
	if changed {
		c.Save()
	}
	return c
}

// NormalizePeerAddr formats an address as "host:port" using DefaultPort when omitted.
func NormalizePeerAddr(addr string) string {
	a := strings.TrimSpace(addr)
	if a == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(a); err != nil {
		a = net.JoinHostPort(strings.Trim(a, "[]"), strconv.Itoa(DefaultPort))
	}
	return a
}

func peerHostOnly(addr string) string {
	h, _, err := net.SplitHostPort(NormalizePeerAddr(addr))
	if err != nil {
		return strings.TrimSpace(addr)
	}
	return h
}

// EffectiveDeviceName returns the user-customized device name, or fallbackHost if unset.
func (c *Config) EffectiveDeviceName(fallbackHost string) string {
	if n := strings.TrimSpace(c.DeviceName); n != "" {
		return n
	}
	if fallbackHost != "" {
		return fallbackHost
	}
	return "WhiteDesk-PC"
}

// AutoCheckUpdateEnabled reports whether automatic startup update checks are enabled (defaults to true).
func (c *Config) AutoCheckUpdateEnabled() bool {
	if c.AutoCheckUpdate == nil {
		return true
	}
	return *c.AutoCheckUpdate
}

// SetAutoCheckUpdate updates the persistent automatic update check setting.
func (c *Config) SetAutoCheckUpdate(enabled bool) {
	v := enabled
	c.AutoCheckUpdate = &v
}

func samePeerIdentity(p SavedPeer, deviceID, normAddr, hostOnly, name string) bool {
	if deviceID != "" && p.DeviceID != "" {
		return strings.EqualFold(p.DeviceID, deviceID)
	}
	pNorm := NormalizePeerAddr(p.Addr)
	if normAddr != "" && strings.EqualFold(pNorm, normAddr) {
		return true
	}
	if hostOnly != "" && strings.EqualFold(peerHostOnly(pNorm), hostOnly) {
		return true
	}
	if deviceID == "" && p.DeviceID == "" && name != "" && p.Name != "" && strings.EqualFold(p.Name, name) {
		return true
	}
	return false
}

// RememberPeer saves or updates a remote computer's password and identity, moving it to the front.
func (c *Config) RememberPeer(addr, name, password string) {
	c.RememberPeerWithID("", addr, name, password)
}

// RememberPeerWithID saves or updates a remote computer's password, DeviceID, and Name.
func (c *Config) RememberPeerWithID(deviceID, addr, name, password string) {
	norm := NormalizePeerAddr(addr)
	if norm == "" {
		return
	}
	deviceID = strings.TrimSpace(deviceID)
	name = strings.TrimSpace(name)
	hostOnly := peerHostOnly(norm)
	now := time.Now().Unix()

	c.LastHost = norm
	c.LastPassword = password

	entry := SavedPeer{
		DeviceID:  deviceID,
		Addr:      norm,
		Name:      name,
		Password:  password,
		UpdatedAt: now,
	}
	out := make([]SavedPeer, 0, len(c.SavedPeers)+1)
	out = append(out, entry)
	for _, p := range c.SavedPeers {
		if samePeerIdentity(p, deviceID, norm, hostOnly, name) {
			if out[0].DeviceID == "" && p.DeviceID != "" {
				out[0].DeviceID = p.DeviceID
			}
			if out[0].Name == "" && p.Name != "" {
				out[0].Name = p.Name
			}
			if out[0].Remark == "" && p.Remark != "" {
				out[0].Remark = p.Remark
			}
			if out[0].Password == "" && p.Password != "" {
				out[0].Password = p.Password
			}
			continue
		}
		out = append(out, p)
		if len(out) >= 32 {
			break
		}
	}
	c.SavedPeers = out
}

// SetPeerRemark sets or clears a custom remark/alias for a remote device.
func (c *Config) SetPeerRemark(deviceID, addr, name, remark string) {
	norm := NormalizePeerAddr(addr)
	hostOnly := peerHostOnly(norm)
	deviceID = strings.TrimSpace(deviceID)
	name = strings.TrimSpace(name)
	remark = strings.TrimSpace(remark)

	for i := range c.SavedPeers {
		if samePeerIdentity(c.SavedPeers[i], deviceID, norm, hostOnly, name) {
			c.SavedPeers[i].Remark = remark
			if deviceID != "" && c.SavedPeers[i].DeviceID == "" {
				c.SavedPeers[i].DeviceID = deviceID
			}
			if norm != "" {
				c.SavedPeers[i].Addr = norm
			}
			if name != "" && c.SavedPeers[i].Name == "" {
				c.SavedPeers[i].Name = name
			}
			return
		}
	}
	if remark != "" && norm != "" {
		c.SavedPeers = append([]SavedPeer{{
			DeviceID:  deviceID,
			Addr:      norm,
			Name:      name,
			Remark:    remark,
			UpdatedAt: time.Now().Unix(),
		}}, c.SavedPeers...)
	}
}

// LookupRemark returns any custom remark saved for a remote device.
func (c *Config) LookupRemark(deviceID, addr, name string) string {
	norm := NormalizePeerAddr(addr)
	hostOnly := peerHostOnly(norm)
	deviceID = strings.TrimSpace(deviceID)
	name = strings.TrimSpace(name)
	for _, p := range c.SavedPeers {
		if samePeerIdentity(p, deviceID, norm, hostOnly, name) && p.Remark != "" {
			return p.Remark
		}
	}
	return ""
}

// ForgetPeerPassword clears the saved password for a device (keeping any custom remark).
func (c *Config) ForgetPeerPassword(deviceID, addr, name string) {
	norm := NormalizePeerAddr(addr)
	hostOnly := peerHostOnly(norm)
	deviceID = strings.TrimSpace(deviceID)
	name = strings.TrimSpace(name)

	if strings.EqualFold(NormalizePeerAddr(c.LastHost), norm) {
		c.LastPassword = ""
	}
	out := c.SavedPeers[:0]
	for _, p := range c.SavedPeers {
		if samePeerIdentity(p, deviceID, norm, hostOnly, name) {
			p.Password = ""
			if p.Remark == "" {
				continue
			}
		}
		out = append(out, p)
	}
	c.SavedPeers = out
}

// RemovePeer completely deletes a saved peer entry from history.
func (c *Config) RemovePeer(deviceID, addr, name string) {
	norm := NormalizePeerAddr(addr)
	hostOnly := peerHostOnly(norm)
	deviceID = strings.TrimSpace(deviceID)
	name = strings.TrimSpace(name)
	if strings.EqualFold(NormalizePeerAddr(c.LastHost), norm) {
		c.LastHost = ""
		c.LastPassword = ""
	}
	out := c.SavedPeers[:0]
	for _, p := range c.SavedPeers {
		if samePeerIdentity(p, deviceID, norm, hostOnly, name) {
			continue
		}
		out = append(out, p)
	}
	c.SavedPeers = out
}

// LookupPassword finds a remembered password for a remote PC by DeviceID, address,
// IP host, or discovered computer name.
func (c *Config) LookupPassword(addr, name string) (string, bool) {
	return c.LookupPasswordWithID("", addr, name)
}

// LookupPasswordWithID finds a remembered password prioritizing DeviceID first.
func (c *Config) LookupPasswordWithID(deviceID, addr, name string) (string, bool) {
	norm := NormalizePeerAddr(addr)
	hostOnly := peerHostOnly(norm)
	deviceID = strings.TrimSpace(deviceID)
	name = strings.TrimSpace(name)

	if deviceID != "" {
		for _, p := range c.SavedPeers {
			if p.DeviceID != "" && strings.EqualFold(p.DeviceID, deviceID) && p.Password != "" {
				return p.Password, true
			}
		}
	}
	if norm != "" {
		for _, p := range c.SavedPeers {
			if strings.EqualFold(NormalizePeerAddr(p.Addr), norm) && p.Password != "" {
				return p.Password, true
			}
		}
	}
	if hostOnly != "" {
		for _, p := range c.SavedPeers {
			if strings.EqualFold(peerHostOnly(p.Addr), hostOnly) && p.Password != "" {
				return p.Password, true
			}
		}
	}
	if name != "" {
		for _, p := range c.SavedPeers {
			if p.Name != "" && strings.EqualFold(p.Name, name) && p.Password != "" {
				return p.Password, true
			}
		}
	}
	return "", false
}

// Save writes the config to both SharedDir (when accessible) and UserDir so
// the SYSTEM daemon and user UI stay synchronized.
func (c *Config) Save() error {
	b, _ := json.MarshalIndent(c, "", "  ")
	var firstErr error
	if runtime.GOOS == "windows" {
		sp := filepath.Join(SharedDir(), "config.json")
		if err := os.MkdirAll(filepath.Dir(sp), 0o777); err == nil {
			if err := os.WriteFile(sp, b, 0o666); err == nil {
				c.path = sp
			} else {
				firstErr = err
			}
		}
	}
	up := filepath.Join(UserDir(), "config.json")
	if !isSystemProfile(up) {
		if err := os.MkdirAll(filepath.Dir(up), 0o755); err == nil {
			if err := os.WriteFile(up, b, 0o600); err == nil {
				return nil
			} else if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func daemonStatePath() string {
	return filepath.Join(SharedDir(), "daemon_state.json")
}

// WriteDaemonState atomically updates the live background service status file.
func WriteDaemonState(st DaemonState) {
	st.UpdatedAt = time.Now().Unix()
	p := daemonStatePath()
	os.MkdirAll(filepath.Dir(p), 0o777)
	b, _ := json.Marshal(st)
	tmp := p + ".tmp"
	if os.WriteFile(tmp, b, 0o666) == nil {
		os.Rename(tmp, p)
	}
}

// ClearDaemonState marks the background daemon stopped immediately.
func ClearDaemonState() {
	os.Remove(daemonStatePath())
}

// ReadDaemonState returns the background service status if updated within the last 6s.
func ReadDaemonState() (DaemonState, bool) {
	var st DaemonState
	b, err := os.ReadFile(daemonStatePath())
	if err != nil || json.Unmarshal(b, &st) != nil {
		return st, false
	}
	if !st.Running || time.Now().Unix()-st.UpdatedAt > 6 {
		return st, false
	}
	return st, true
}
