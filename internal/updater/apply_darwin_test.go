//go:build darwin

package updater

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnclosingAppBundle(t *testing.T) {
	if app, ok := enclosingAppBundle("/Applications/WhiteDesk.app/Contents/MacOS/WhiteDesk"); !ok || app != "/Applications/WhiteDesk.app" {
		t.Fatalf("enclosingAppBundle got (%q, %v), want (/Applications/WhiteDesk.app, true)", app, ok)
	}
	if _, ok := enclosingAppBundle("/usr/local/bin/WhiteDesk"); ok {
		t.Fatal("raw binary path should not report bundle=true")
	}
}

func TestSwapDirAtomicSuccessAndRollback(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "WhiteDesk.app")
	newDir := filepath.Join(tmp, "stage", "WhiteDesk.app")
	if err := os.MkdirAll(filepath.Join(target, "Contents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "Contents", "ver.txt"), []byte("1.2.1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(newDir, "Contents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "Contents", "ver.txt"), []byte("1.2.2"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := swapDirAtomic(newDir, target); err != nil {
		t.Fatalf("swapDirAtomic failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(target, "Contents", "ver.txt"))
	if err != nil || string(got) != "1.2.2" {
		t.Fatalf("after swap got %q (%v), want 1.2.2", got, err)
	}

	// Verify rollback preserves existing target if promoting stagedNew fails.
	failNew := filepath.Join(tmp, "stage2", "WhiteDesk.app")
	_ = os.MkdirAll(filepath.Join(failNew, "Contents"), 0o755)
	_ = os.WriteFile(filepath.Join(failNew, "Contents", "ver.txt"), []byte("1.2.3"), 0o644)

	calls := 0
	err = swapDirAtomicWithRename(failNew, target, func(oldp, newp string) error {
		calls++
		// Call 1: move newDir -> stagedNew (succeed)
		// Call 2: move target -> backup (succeed)
		// Call 3: move stagedNew -> target (fail to trigger rollback)
		if calls == 3 {
			return errors.New("simulated swap failure")
		}
		return os.Rename(oldp, newp)
	})
	if err == nil {
		t.Fatal("expected swap error, got nil")
	}
	afterRB, err := os.ReadFile(filepath.Join(target, "Contents", "ver.txt"))
	if err != nil || string(afterRB) != "1.2.2" {
		t.Fatalf("rollback failed: got %q (%v), want 1.2.2", afterRB, err)
	}
}

func TestRelaunchShellCmdNoDuplicateOpen(t *testing.T) {
	bundleCmd := relaunchShellCmd(true)
	for _, want := range []string{"kill -TERM", "kill -KILL", "lsregister -f", `open "$2"`} {
		if !strings.Contains(bundleCmd, want) {
			t.Fatalf("bundle relaunch command missing %q: %s", want, bundleCmd)
		}
	}
	if strings.Contains(bundleCmd, "open -n") {
		t.Fatalf("bundle relaunch command must not force duplicate instance with open -n: %s", bundleCmd)
	}

	binCmd := relaunchShellCmd(false)
	for _, want := range []string{"kill -TERM", "kill -KILL", `"$2"`} {
		if !strings.Contains(binCmd, want) {
			t.Fatalf("binary relaunch command missing %q: %s", want, binCmd)
		}
	}
	if strings.Contains(binCmd, "lsregister") || strings.Contains(binCmd, "open ") {
		t.Fatalf("binary relaunch command should invoke binary directly without lsregister/open: %s", binCmd)
	}
}
