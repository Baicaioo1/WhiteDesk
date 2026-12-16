//go:build darwin && cgo

package main

import (
	"runtime"

	"landesk/internal/uimac"
)

func init() {
	// AppKit NSApplication main runloop must execute on the main OS thread.
	runtime.LockOSThread()
}

func main() {
	uimac.Run()
}
