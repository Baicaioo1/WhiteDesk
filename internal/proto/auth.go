package proto

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"sync"
	"time"
)

// Security model:
//   - Every connection is TLS 1.3 with an ephemeral self-signed certificate.
//   - Both sides then prove knowledge of the shared password with HMACs bound
//     to the TLS session (exported keying material). A man-in-the-middle
//     terminating TLS gets different keying material and fails the proof, so
//     certificate verification is not needed.

var magic = []byte("LDSK1")

const exporterLabel = "EXPORTER-landesk-auth"

var keyCache sync.Map // password -> []byte

func deriveKey(password string) []byte {
	if k, ok := keyCache.Load(password); ok {
		return k.([]byte)
	}
	k, err := pbkdf2.Key(sha256.New, password, []byte("landesk/v1"), 100000, 32)
	if err != nil {
		panic(err)
	}
	keyCache.Store(password, k)
	return k
}

func proof(key []byte, who string, ekm, nc, ns []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(who))
	m.Write(ekm)
	m.Write(nc)
	m.Write(ns)
	return m.Sum(nil)
}

// ServerTLSConfig creates a TLS config with a fresh self-signed certificate.
func ServerTLSConfig() (*tls.Config, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "landesk"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, err
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}, nil
}

// DialRaw opens the underlying TCP connection; replaceable in tests.
var DialRaw = func(addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: 3 * time.Second, KeepAlive: 4 * time.Second}
	return d.Dial("tcp", addr)
}

func tuneTCP(c net.Conn, channel byte) {
	tc, ok := c.(*net.TCPConn)
	if !ok {
		return
	}
	tc.SetNoDelay(true)
	if channel == ChanFile {
		tc.SetReadBuffer(2 << 20)
		tc.SetWriteBuffer(2 << 20)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(15 * time.Second)
		return
	}
	// Keep interactive buffers modest (256 KB) to prevent multi-frame bufferbloat
	// spikes during sudden full-screen window drags over Wi-Fi.
	tc.SetReadBuffer(256 << 10)
	tc.SetWriteBuffer(256 << 10)
}

// Dial connects to a host, authenticates and opens a channel of the given type.
func Dial(addr, password string, channel byte) (*Conn, error) {
	raw, err := DialRaw(addr)
	if err != nil {
		return nil, err
	}
	tuneTCP(raw, channel)
	tc := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}) //nolint:gosec // channel-bound password auth below
	raw.SetDeadline(time.Now().Add(10 * time.Second))
	if err := tc.Handshake(); err != nil {
		raw.Close()
		return nil, err
	}
	if err := clientAuth(tc, password, channel); err != nil {
		raw.Close()
		return nil, err
	}
	raw.SetDeadline(time.Time{})
	return NewConnForChannel(tc, channel), nil
}

func clientAuth(tc *tls.Conn, password string, channel byte) error {
	st := tc.ConnectionState()
	ekm, err := st.ExportKeyingMaterial(exporterLabel, nil, 32)
	if err != nil {
		return err
	}
	nc := make([]byte, 32)
	rand.Read(nc)
	hello := append(append(append([]byte{}, magic...), channel), nc...)
	if _, err := tc.Write(hello); err != nil {
		return err
	}
	ns := make([]byte, 32)
	if _, err := io.ReadFull(tc, ns); err != nil {
		return err
	}
	key := deriveKey(password)
	if _, err := tc.Write(proof(key, "C", ekm, nc, ns)); err != nil {
		return err
	}
	var status [1]byte
	if _, err := io.ReadFull(tc, status[:]); err != nil {
		return err
	}
	if status[0] != 0 {
		return ErrBadPassword
	}
	sp := make([]byte, 32)
	if _, err := io.ReadFull(tc, sp); err != nil {
		return err
	}
	if !hmac.Equal(sp, proof(key, "S", ekm, nc, ns)) {
		return errors.New("服务器身份验证失败（可能存在中间人攻击）")
	}
	return nil
}

// Accept performs the server side of the handshake on an accepted TCP
// connection and returns the authenticated connection and its channel type.
func Accept(raw net.Conn, cfg *tls.Config, password string) (*Conn, byte, error) {
	tuneTCP(raw, ChanControl)
	tc := tls.Server(raw, cfg)
	raw.SetDeadline(time.Now().Add(10 * time.Second))
	if err := tc.Handshake(); err != nil {
		return nil, 0, err
	}
	st := tc.ConnectionState()
	ekm, err := st.ExportKeyingMaterial(exporterLabel, nil, 32)
	if err != nil {
		return nil, 0, err
	}
	hello := make([]byte, len(magic)+1+32)
	if _, err := io.ReadFull(tc, hello); err != nil {
		return nil, 0, err
	}
	if string(hello[:len(magic)]) != string(magic) {
		return nil, 0, errors.New("bad protocol magic")
	}
	channel := hello[len(magic)]
	nc := hello[len(magic)+1:]
	ns := make([]byte, 32)
	rand.Read(ns)
	if _, err := tc.Write(ns); err != nil {
		return nil, 0, err
	}
	cp := make([]byte, 32)
	if _, err := io.ReadFull(tc, cp); err != nil {
		return nil, 0, err
	}
	key := deriveKey(password)
	if !hmac.Equal(cp, proof(key, "C", ekm, nc, ns)) {
		time.Sleep(time.Second) // slow down brute force
		tc.Write([]byte{1})
		return nil, 0, ErrBadPassword
	}
	if _, err := tc.Write(append([]byte{0}, proof(key, "S", ekm, nc, ns)...)); err != nil {
		return nil, 0, err
	}
	if channel < ChanControl || channel > ChanFile {
		return nil, 0, fmt.Errorf("unknown channel %d", channel)
	}
	if channel == ChanFile {
		tuneTCP(raw, ChanFile)
	}
	raw.SetDeadline(time.Time{})
	return NewConnForChannel(tc, channel), channel, nil
}
