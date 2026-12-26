package proto

import (
	"net"
	"sync"
	"testing"
	"time"
)

func TestSPAKE2AuthRoundTripAndSecurity(t *testing.T) {
	origDelay := BadPasswordDelay
	BadPasswordDelay = 5 * time.Millisecond
	t.Cleanup(func() { BadPasswordDelay = origDelay })

	cfg, err := ServerTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	// 1. Happy path LDSK2 SPAKE2
	var srvErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		raw, err := ln.Accept()
		if err != nil {
			srvErr = err
			return
		}
		defer raw.Close()
		c, ch, err := Accept(raw, cfg, "s3cr3t-pass")
		if err != nil {
			srvErr = err
			return
		}
		if ch != ChanControl {
			srvErr = err
		}
		c.Close()
	}()
	conn, fp, err := DialWithPin(ln.Addr().String(), "s3cr3t-pass", ChanControl, "")
	if err != nil {
		t.Fatalf("DialWithPin LDSK2 failed: %v", err)
	}
	if len(fp) != 64 {
		t.Fatalf("expected 64-hex cert fingerprint, got %q", fp)
	}
	conn.Close()
	wg.Wait()
	if srvErr != nil {
		t.Fatalf("server accept failed: %v", srvErr)
	}

	// 2. Wrong password rejected before client sends proof
	wg.Add(1)
	go func() {
		defer wg.Done()
		raw, err := ln.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		_, _, _ = Accept(raw, cfg, "right-password")
	}()
	if _, _, err := DialWithPin(ln.Addr().String(), "wrong-password", ChanControl, fp); err == nil {
		t.Fatal("expected wrong password rejection")
	}
	wg.Wait()

	// 3. Pin mismatch rejected before sending any auth message
	wg.Add(1)
	go func() {
		defer wg.Done()
		raw, err := ln.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		_, _, _ = Accept(raw, cfg, "s3cr3t-pass")
	}()
	if _, _, err := DialWithPin(ln.Addr().String(), "s3cr3t-pass", ChanControl, "0000000000000000000000000000000000000000000000000000000000000000"); err == nil {
		t.Fatal("expected cert pin mismatch error")
	}
	wg.Wait()

	// 4. Legacy LDSK1 server still accepted via Accept & fallback
	wg.Add(1)
	go func() {
		defer wg.Done()
		raw, err := ln.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		c, _, err := Accept(raw, cfg, "legacy-pw")
		if err == nil {
			c.Close()
		}
	}()
	legacyConn, _, err := dialOnce(ln.Addr().String(), "legacy-pw", ChanControl, "", false)
	if err != nil {
		t.Fatalf("legacy LDSK1 failed: %v", err)
	}
	legacyConn.Close()
	wg.Wait()
}
