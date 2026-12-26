//go:build windows

package ui

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"landesk/internal/config"
	"landesk/internal/discovery"
	"landesk/internal/host"
	"landesk/internal/win"
)

// runServiceMode runs in Session 0 under NT AUTHORITY\SYSTEM (started at boot
// by Windows Service Control Manager BEFORE user login and immediately after
// Windows Update reboots). It keeps the machine awake and spawns/supervises
// `landesk.exe --agent` inside the active physical console session.
func runServiceMode() {
	log.Printf("WhiteDeskSvc starting (Session 0 supervisor)")
	win.KeepSystemAwake(false)
	defer win.AllowSleep()

	err := win.RunWindowsService(func(stop <-chan struct{}, sessChanged <-chan struct{}) {
		var child syscall.Handle
		var childSess uint32 = 0xFFFFFFFF
		defer func() {
			win.TerminateAndClose(&child)
			config.ClearDaemonState()
		}()

		exe := exePath()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()

		step := func() {
			cfg := config.Load()
			if !cfg.HostEnabled {
				if child != 0 {
					log.Printf("HostEnabled=false; stopping console agent")
					// Allow --agent up to 700ms to send MsgHostExit cleanly via srv.Close().
					_ = win.WaitProcessExit(child, 700)
					win.TerminateAndClose(&child)
					childSess = 0xFFFFFFFF
					config.ClearDaemonState()
				}
				return
			}
			sid := win.ActiveConsoleSessionID()
			if sid == 0xFFFFFFFF {
				return
			}
			if child != 0 && (sid != childSess || win.WaitProcessExit(child, 0)) {
				log.Printf("console session changed (%d -> %d) or agent exited; restarting", childSess, sid)
				win.TerminateAndClose(&child)
				childSess = 0xFFFFFFFF
			}
			if child == 0 {
				h, err := win.SpawnSystemProcessInSession(sid, exe, "--agent")
				if err != nil {
					log.Printf("SpawnSystemProcessInSession(%d) failed: %v", sid, err)
					return
				}
				child = h
				childSess = sid
				log.Printf("spawned SYSTEM console agent in session %d", sid)
			}
		}

		step()
		for {
			select {
			case <-stop:
				log.Printf("WhiteDeskSvc stopping")
				return
			case <-sessChanged:
				time.Sleep(150 * time.Millisecond)
				step()
			case <-ticker.C:
				step()
			}
		}
	})
	if err != nil {
		log.Printf("RunWindowsService failed: %v", err)
	}
}

// runAgentMode runs headless inside the physical GPU console session as
// NT AUTHORITY\SYSTEM (spawned by LanDeskSvc). It wakes the display, follows
// desktop switches (Default <-> Winlogon for UAC / Lock Screen / Login Screen),
// and serves ultra-low-latency GPU H.264 remote desktop 24/7.
func runAgentMode() {
	log.Printf("WhiteDesk console agent starting (isSystem=%v isAdmin=%v)", win.IsSystem(), win.IsAdmin())
	win.SwitchToInputDesktop()
	win.WakeDisplay()
	defer win.AllowSleep()
	defer config.ClearDaemonState()

	cfg := config.Load()
	if !cfg.HostEnabled {
		return
	}
	ensureFirewallRule()
	host.CleanTemp(config.TempDir())

	var (
		mu          sync.Mutex
		logs        []string
		clients     int
		controllers []string
		activePort  = cfg.Port
	)
	addLog := func(format string, args ...any) {
		line := time.Now().Format("15:04:05  ") + fmt.Sprintf(format, args...)
		log.Print(line)
		mu.Lock()
		logs = append(logs, line)
		if len(logs) > 20 {
			logs = logs[len(logs)-20:]
		}
		mu.Unlock()
	}
	win.Logf = func(m string) { addLog("%s", m) }

	publishState := func() {
		mu.Lock()
		cpLogs := append([]string(nil), logs...)
		nCli := clients
		cpCtrls := append([]string(nil), controllers...)
		mu.Unlock()
		config.WriteDaemonState(config.DaemonState{
			PID:         os.Getpid(),
			Running:     true,
			System:      win.IsSystem(),
			Clients:     nCli,
			Controllers: cpCtrls,
			Port:        activePort,
			Logs:        cpLogs,
		})
	}

	clip, _ := newHostClipboard()
	if clip != nil {
		defer clip.Close()
	}

	curName := cfg.EffectiveDeviceName(hostname())
	srv := &host.Server{
		Password:      cfg.Password,
		Name:          curName,
		DeviceID:      cfg.DeviceID,
		InboxDir:      cfg.InboxDir,
		TempDir:       config.TempDir(),
		Elevated:      win.IsAdmin() || win.IsSystem(),
		Screen:        win.Screen{},
		Input:         win.Injector{},
		DropResolver:  win.ResolveDropFolder,
		WakeDisplay:   win.WakeDisplay,
		SwitchDesktop: win.SwitchToInputDesktop,
		PowerAction:   win.SystemPowerAction,
		Logf:          addLog,
		OnClients: func(n int) {
			mu.Lock()
			clients = n
			mu.Unlock()
			win.KeepSystemAwake(n > 0)
			publishState()
		},
		OnControllers: func(names []string) {
			mu.Lock()
			controllers = append([]string(nil), names...)
			mu.Unlock()
			publishState()
		},
	}
	if clip != nil {
		srv.Clip = clip
	}

	boundPort, listenErr := srv.ListenAuto(cfg.Port)
	if listenErr != nil {
		log.Printf("agent listen :%d (+fallbacks) failed: %v", cfg.Port, listenErr)
		return
	}
	activePort = boundPort
	if boundPort != cfg.Port {
		addLog("端口 %d 被占用，已自动切换至端口 %d", cfg.Port, boundPort)
	}
	defer srv.Close()

	var discCancel context.CancelFunc
	startDisc := func(nm string) {
		if discCancel != nil {
			discCancel()
		}
		dctx, dcancel := context.WithCancel(context.Background())
		discCancel = dcancel
		go func(id, name string, port int) {
			defer func() { recover() }()
			discovery.RespondWithID(dctx, id, name, port)
		}(cfg.DeviceID, nm, activePort)
	}
	startDisc(curName)
	defer func() {
		if discCancel != nil {
			discCancel()
		}
	}()

	addLog("系统级守护服务已就绪 — 锁屏/UAC/更新重启后自动恢复可连")
	publishState()

	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	cfgPath := filepath.Join(config.SharedDir(), "config.json")
	var lastCfgMod time.Time
	var lastStatePub time.Time
	for range ticker.C {
		if st, err := os.Stat(cfgPath); err == nil && st.ModTime().Equal(lastCfgMod) {
			// Skip redundant disk read/JSON unmarshal when config.json has not changed.
		} else {
			if st, err := os.Stat(cfgPath); err == nil {
				lastCfgMod = st.ModTime()
			}
			latest := config.Load()
			if !latest.HostEnabled {
				addLog("被控开关已关闭，停止守护监听")
				return
			}
			if latest.Password != "" && latest.Password != cfg.Password {
				cfg.Password = latest.Password
				srv.SetPassword(latest.Password)
				addLog("已同步更新远程访问密码")
			}
			if nextName := latest.EffectiveDeviceName(hostname()); nextName != curName {
				curName = nextName
				srv.SetName(curName)
				startDisc(curName)
				addLog("已同步更新本机设备名称为「%s」", curName)
			}
			if isSafeSystemInboxDir(latest.InboxDir) {
				srv.SetInboxDir(latest.InboxDir)
			}
		}
		// Retry attaching clipboard if desktop wasn't ready during early boot.
		if srv.GetClipboard() == nil {
			if c, err := newHostClipboard(); err == nil {
				clip = c
				srv.SetClipboard(c)
			}
		}
		mu.Lock()
		nCli := clients
		mu.Unlock()
		win.KeepSystemAwake(nCli > 0)
		if time.Since(lastStatePub) >= 2500*time.Millisecond {
			lastStatePub = time.Now()
			publishState()
		}
	}
}
