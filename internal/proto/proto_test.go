package proto

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"net"
	"sync"
	"testing"
)

func TestDecodersRejectTruncatedSlices(t *testing.T) {
	if _, _, _, _, err := DecFileChunkHeader([]byte{1, 2, 3}); err == nil {
		t.Fatal("expected short chunk header error")
	}
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	conn1 := NewConn(c1)
	conn2 := NewConn(c2)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 32; i++ {
			_ = conn1.WriteMsg(MsgPing, []byte("ok"))
		}
	}()
	for i := 0; i < 32; i++ {
		if _, b, err := conn2.ReadMsg(); err != nil || string(b) != "ok" {
			t.Fatalf("msg %d err=%v body=%q", i, err, b)
		}
	}
	wg.Wait()
}

func TestReadMsgRejectsOversizedFrame(t *testing.T) {
	var hdr [5]byte
	hdr[0] = MsgFrame
	binary.LittleEndian.PutUint32(hdr[1:], MaxMessage+1)
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	go func() {
		_, _ = c1.Write(hdr[:])
		_ = c1.Close()
	}()
	if _, _, err := NewConn(c2).ReadMsg(); err == nil {
		t.Fatal("expected oversized message error")
	}
}

func FuzzReadMsgInto(f *testing.F) {
	f.Add([]byte{MsgPing, 0, 0, 0, 0})
	f.Add([]byte{MsgFrame, 3, 0, 0, 0, 1, 2, 3})
	f.Add([]byte{MsgFrame, 0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, data []byte) {
		c := &Conn{r: bufio.NewReader(bytes.NewReader(data))}
		var scratch [64]byte
		_, _, _ = c.ReadMsgInto(scratch[:0])
	})
}
