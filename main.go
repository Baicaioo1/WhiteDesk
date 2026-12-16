//go:build windows

// WhiteDesk: control another Windows PC on the LAN and move files seamlessly.
package main

import (
	"runtime"

	"landesk/internal/ui"
)

func init() {
	// Win32 windows belong to the thread that created them.
	runtime.LockOSThread()
}

func main() {
	ui.Run()
}
