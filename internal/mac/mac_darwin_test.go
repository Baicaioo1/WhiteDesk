//go:build darwin && cgo

package mac

import (
	"path/filepath"
	"testing"
)

func TestMacCursorIDAndDropResolverSafe(t *testing.T) {
	id := (Screen{}).CursorID()
	if id == 0 {
		t.Fatalf("CursorID returned hidden 0, want visible cursor")
	}
	fb := t.TempDir()
	got := ResolveDropFolder(10, 10, fb)
	if got == "" {
		t.Fatalf("ResolveDropFolder returned empty path")
	}
}

func TestAcquireSingleInstance(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "whitedesk.lock")
	f1, ok := AcquireSingleInstance(lockPath)
	if !ok || f1 == nil {
		t.Fatalf("first AcquireSingleInstance should succeed")
	}
	f2, ok2 := AcquireSingleInstance(lockPath)
	if ok2 || f2 != nil {
		if f2 != nil {
			f2.Close()
		}
		f1.Close()
		t.Fatalf("second AcquireSingleInstance while held should fail")
	}
	f1.Close()
	f3, ok3 := AcquireSingleInstance(lockPath)
	if !ok3 || f3 == nil {
		t.Fatalf("AcquireSingleInstance after release should succeed")
	}
	f3.Close()
}

func TestMacH264ColorMapping(t *testing.T) {
	if err := SelfTestH264Color(); err != nil {
		t.Fatal(err)
	}
}
