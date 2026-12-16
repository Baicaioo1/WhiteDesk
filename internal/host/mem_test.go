package host_test

import (
	"errors"
	"net"
	"sync"

	"landesk/internal/proto"
)

// memListener is an in-memory net.Listener (the sandbox forbids sockets).
type memListener struct {
	ch   chan net.Conn
	once sync.Once
	done chan struct{}
}

func newMemListener() *memListener {
	l := &memListener{ch: make(chan net.Conn), done: make(chan struct{})}
	proto.DialRaw = func(addr string) (net.Conn, error) {
		a, b := net.Pipe()
		select {
		case l.ch <- b:
			return a, nil
		case <-l.done:
			return nil, errors.New("closed")
		}
	}
	return l
}

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, errors.New("closed")
	}
}
func (l *memListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *memListener) Addr() net.Addr { return memAddr{} }

type memAddr struct{}

func (memAddr) Network() string { return "mem" }
func (memAddr) String() string  { return "127.0.0.1:7890" }
