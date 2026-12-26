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
	"encoding/hex"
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
//   - LDSK2 uses P-256 SPAKE2 bound to TLS exported keying material where the
//     server proves knowledge first, preventing offline dictionary attacks even
//     against a rogue LAN server. Legacy LDSK1 remains supported for v1.2.8 peers.

var (
	magicV2          = []byte("LDSK2")
	magic            = []byte("LDSK1")
	BadPasswordDelay = time.Second
	spakeOnce        sync.Once
	spakeM           point
	spakeN           point
	spakeKeyCache    sync.Map // password -> *big.Int
)

type point struct{ x, y *big.Int }

func p256Curve() elliptic.Curve { return elliptic.P256() }

func hashToPoint(label string) point {
	c := p256Curve()
	params := c.Params()
	three := big.NewInt(3)
	for ctr := uint32(0); ; ctr++ {
		h := sha256.New()
		h.Write([]byte(label))
		h.Write([]byte{byte(ctr >> 24), byte(ctr >> 16), byte(ctr >> 8), byte(ctr)})
		sum := h.Sum(nil)
		x := new(big.Int).SetBytes(sum)
		x.Mod(x, params.P)
		// y^2 = x^3 - 3x + b (mod p)
		rhs := new(big.Int).Mul(x, x)
		rhs.Mod(rhs, params.P)
		rhs.Mul(rhs, x)
		rhs.Mod(rhs, params.P)
		tx := new(big.Int).Mul(three, x)
		rhs.Sub(rhs, tx)
		rhs.Add(rhs, params.B)
		rhs.Mod(rhs, params.P)
		if y := new(big.Int).ModSqrt(rhs, params.P); y != nil {
			if c.IsOnCurve(x, y) {
				return point{x: x, y: y}
			}
		}
	}
}

func initSpakePoints() {
	spakeOnce.Do(func() {
		spakeM = hashToPoint("WhiteDesk-SPAKE2-P256-M-v2")
		spakeN = hashToPoint("WhiteDesk-SPAKE2-P256-N-v2")
	})
}

func deriveSpakeScalar(password string) *big.Int {
	if v, ok := spakeKeyCache.Load(password); ok {
		return new(big.Int).Set(v.(*big.Int))
	}
	k, err := pbkdf2.Key(sha256.New, password, []byte("landesk/spake2/v2"), 100000, 32)
	if err != nil {
		panic(err)
	}
	n := p256Curve().Params().N
	w := new(big.Int).SetBytes(k)
	w.Mod(w, n)
	if w.Sign() == 0 {
		w.SetInt64(1)
	}
	spakeKeyCache.Store(password, w)
	return new(big.Int).Set(w)
}

func randomScalar() (*big.Int, error) {
	n := p256Curve().Params().N
	for {
		var b [32]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, err
		}
		s := new(big.Int).SetBytes(b[:])
		s.Mod(s, n)
		if s.Sign() > 0 {
			return s, nil
		}
	}
}

func pointAdd(ax, ay, bx, by *big.Int) (*big.Int, *big.Int) {
	return p256Curve().Add(ax, ay, bx, by)
}

func pointNeg(x, y *big.Int) (*big.Int, *big.Int) {
	p := p256Curve().Params().P
	ny := new(big.Int).Sub(p, y)
	ny.Mod(ny, p)
	return new(big.Int).Set(x), ny
}

func spakeTranscriptKeys(channel byte, ekm, xBytes, yBytes []byte, kx, ky *big.Int) (ks, kc []byte) {
	h := sha256.New()
	h.Write(magicV2)
	h.Write([]byte{channel})
	h.Write(ekm)
	h.Write(xBytes)
	h.Write(yBytes)
	var xb, yb [32]byte
	kx.FillBytes(xb[:])
	ky.FillBytes(yb[:])
	h.Write(xb[:])
	h.Write(yb[:])
	tt := h.Sum(nil)

	ms := hmac.New(sha256.New, tt)
	ms.Write([]byte("server-confirm"))
	ks = ms.Sum(nil)

	mc := hmac.New(sha256.New, tt)
	mc.Write([]byte("client-confirm"))
	kc = mc.Sum(nil)
	return ks, kc
}

func spakeMAC(key []byte, tag string, ekm, xBytes, yBytes []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(tag))
	m.Write(ekm)
	m.Write(xBytes)
	m.Write(yBytes)
	return m.Sum(nil)
}

// CertFingerprint returns the SHA-256 hex fingerprint of the peer's leaf TLS certificate.
func CertFingerprint(tc *tls.Conn) string {
	st := tc.ConnectionState()
	if len(st.PeerCertificates) == 0 {
		return ""
	}
	sum := sha256.Sum256(st.PeerCertificates[0].Raw)
	return hex.EncodeToString(sum[:])
}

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

// Dial connects to a host, authenticates with LDSK2 SPAKE2 (falling back to
// legacy LDSK1 only for older v1.2.8 hosts), and opens a channel.
func Dial(addr, password string, channel byte) (*Conn, error) {
	conn, _, err := DialWithPin(addr, password, channel, "")
	return conn, err
}

// DialWithPin connects and optionally verifies a pinned SHA-256 leaf cert fingerprint.
// When expectedFP is set, mismatch fails immediately and LDSK1 downgrade is disabled.
func DialWithPin(addr, password string, channel byte, expectedFP string) (*Conn, string, error) {
	conn, fp, err := dialOnce(addr, password, channel, expectedFP, true)
	if err == nil || expectedFP != "" || errors.Is(err, ErrBadPassword) || !isLegacyFallbackErr(err) {
		return conn, fp, err
	}
	return dialOnce(addr, password, channel, "", false)
}

func isLegacyFallbackErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	s := err.Error()
	return s == "bad protocol magic" || s == "server rejected LDSK2"
}

func dialOnce(addr, password string, channel byte, expectedFP string, useV2 bool) (*Conn, string, error) {
	raw, err := DialRaw(addr)
	if err != nil {
		return nil, "", err
	}
	tuneTCP(raw, channel)
	tc := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}) //nolint:gosec // channel-bound SPAKE2 / cert pin below
	raw.SetDeadline(time.Now().Add(10 * time.Second))
	if err := tc.Handshake(); err != nil {
		raw.Close()
		return nil, "", err
	}
	fp := CertFingerprint(tc)
	if expectedFP != "" && fp != expectedFP {
		raw.Close()
		return nil, fp, errors.New("服务器证书指纹已变化（可能存在中间人劫持）")
	}
	if useV2 {
		err = clientAuthV2(tc, password, channel)
	} else {
		err = clientAuth(tc, password, channel)
	}
	if err != nil {
		tc.Close()
		return nil, fp, err
	}
	raw.SetDeadline(time.Time{})
	return NewConnForChannel(tc, channel), fp, nil
}

func clientAuthV2(tc *tls.Conn, password string, channel byte) error {
	initSpakePoints()
	c := p256Curve()
	st := tc.ConnectionState()
	ekm, err := st.ExportKeyingMaterial(exporterLabel, nil, 32)
	if err != nil {
		return err
	}
	x, err := randomScalar()
	if err != nil {
		return err
	}
	w := deriveSpakeScalar(password)
	xGx, xGy := c.ScalarBaseMult(x.Bytes())
	wMx, wMy := c.ScalarMult(spakeM.x, spakeM.y, w.Bytes())
	Xx, Xy := pointAdd(xGx, xGy, wMx, wMy)
	xBytes := elliptic.Marshal(c, Xx, Xy)
	if len(xBytes) != 65 {
		return errors.New("invalid client SPAKE2 point")
	}

	hello := make([]byte, 0, len(magicV2)+1+len(xBytes))
	hello = append(hello, magicV2...)
	hello = append(hello, channel)
	hello = append(hello, xBytes...)
	if _, err := tc.Write(hello); err != nil {
		return err
	}

	// Server proves password knowledge FIRST (Y || macS), so a rogue server cannot
	// harvest an offline brute-force proof from the client.
	resp := make([]byte, 65+32)
	if _, err := io.ReadFull(tc, resp); err != nil {
		return err
	}
	yBytes := resp[:65]
	macS := resp[65:]
	Yx, Yy := elliptic.Unmarshal(c, yBytes)
	if Yx == nil || Yy == nil {
		return errors.New("server rejected LDSK2")
	}
	wNx, wNy := c.ScalarMult(spakeN.x, spakeN.y, w.Bytes())
	negWNx, negWNy := pointNeg(wNx, wNy)
	diffX, diffY := pointAdd(Yx, Yy, negWNx, negWNy)
	if diffX.Sign() == 0 && diffY.Sign() == 0 {
		return ErrBadPassword
	}
	kx, ky := c.ScalarMult(diffX, diffY, x.Bytes())
	if kx.Sign() == 0 && ky.Sign() == 0 {
		return ErrBadPassword
	}
	ks, kc := spakeTranscriptKeys(channel, ekm, xBytes, yBytes, kx, ky)
	if !hmac.Equal(macS, spakeMAC(ks, "S", ekm, xBytes, yBytes)) {
		// Send 32 zero bytes (zero password-oracle bits) and read server status so
		// client and server synchronize cleanly and the host always records the failure.
		var reject [32]byte
		_, _ = tc.Write(reject[:])
		var status [1]byte
		_, _ = io.ReadFull(tc, status[:])
		return ErrBadPassword
	}
	if _, err := tc.Write(spakeMAC(kc, "C", ekm, xBytes, yBytes)); err != nil {
		return err
	}
	var status [1]byte
	if _, err := io.ReadFull(tc, status[:]); err != nil {
		return err
	}
	if status[0] != 0 {
		return ErrBadPassword
	}
	return nil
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
	hdr := make([]byte, len(magic)+1)
	if _, err := io.ReadFull(tc, hdr); err != nil {
		return nil, 0, err
	}
	protoMagic := hdr[:len(magic)]
	channel := hdr[len(magic)]
	if string(protoMagic) == string(magicV2) {
		if err := serverAuthV2(tc, ekm, password, channel); err != nil {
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
	if string(protoMagic) != string(magic) {
		return nil, 0, errors.New("bad protocol magic")
	}
	nc := make([]byte, 32)
	if _, err := io.ReadFull(tc, nc); err != nil {
		return nil, 0, err
	}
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
		time.Sleep(BadPasswordDelay) // slow down brute force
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

func serverAuthV2(tc *tls.Conn, ekm []byte, password string, channel byte) error {
	initSpakePoints()
	c := p256Curve()
	xBytes := make([]byte, 65)
	if _, err := io.ReadFull(tc, xBytes); err != nil {
		return err
	}
	Xx, Xy := elliptic.Unmarshal(c, xBytes)
	if Xx == nil || Xy == nil {
		return errors.New("invalid client SPAKE2 point")
	}
	y, err := randomScalar()
	if err != nil {
		return err
	}
	w := deriveSpakeScalar(password)
	yGx, yGy := c.ScalarBaseMult(y.Bytes())
	wNx, wNy := c.ScalarMult(spakeN.x, spakeN.y, w.Bytes())
	Yx, Yy := pointAdd(yGx, yGy, wNx, wNy)
	yBytes := elliptic.Marshal(c, Yx, Yy)

	wMx, wMy := c.ScalarMult(spakeM.x, spakeM.y, w.Bytes())
	negWMx, negWMy := pointNeg(wMx, wMy)
	diffX, diffY := pointAdd(Xx, Xy, negWMx, negWMy)
	var kx, ky *big.Int
	if diffX.Sign() == 0 && diffY.Sign() == 0 {
		// Force mismatch cleanly without leaking timing info.
		kx, ky = big.NewInt(1), big.NewInt(1)
	} else {
		kx, ky = c.ScalarMult(diffX, diffY, y.Bytes())
	}
	ks, kc := spakeTranscriptKeys(channel, ekm, xBytes, yBytes, kx, ky)
	resp := make([]byte, 0, 65+32)
	resp = append(resp, yBytes...)
	resp = append(resp, spakeMAC(ks, "S", ekm, xBytes, yBytes)...)
	if _, err := tc.Write(resp); err != nil {
		return err
	}
	macC := make([]byte, 32)
	if _, err := io.ReadFull(tc, macC); err != nil {
		// Any disconnect after Y || macS counts as an auth failure so brute-force lockout cannot be bypassed.
		return ErrBadPassword
	}
	if !hmac.Equal(macC, spakeMAC(kc, "C", ekm, xBytes, yBytes)) {
		time.Sleep(BadPasswordDelay)
		_, _ = tc.Write([]byte{1})
		return ErrBadPassword
	}
	_, err = tc.Write([]byte{0})
	return err
}
