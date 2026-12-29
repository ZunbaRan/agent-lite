package passport

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	fingerprintPrefix = "sha256:"
	tlsCertLifetime   = 10 * 365 * 24 * time.Hour
	// sniffTimeout is how long a new connection may stay silent before the
	// listener gives up on telling TLS from plain HTTP.
	sniffTimeout = 10 * time.Second
	// tlsRecordHandshake is the first byte of every TLS connection: the
	// content type of the ClientHello record. No HTTP method starts with it.
	tlsRecordHandshake = 0x16
)

// CertFingerprint returns the pin of a certificate: "sha256:" followed by the
// lowercase hex SHA-256 of its DER encoding.
func CertFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return fingerprintPrefix + hex.EncodeToString(sum[:])
}

// NormalizeFingerprint brings a pin a person may have copied ("SHA256:AB:CD…")
// to the form CertFingerprint gives. ok is false when it is not a SHA-256.
func NormalizeFingerprint(fp string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(fp))
	s = strings.TrimPrefix(s, fingerprintPrefix)
	s = strings.ReplaceAll(s, ":", "")
	if len(s) != sha256.Size*2 {
		return "", false
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", false
	}
	return fingerprintPrefix + s, true
}

func loadTLSCert(certPath, keyPath string) (tls.Certificate, string, error) {
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if len(cert.Certificate) == 0 {
		return tls.Certificate{}, "", errors.New("passport: the certificate file holds no certificate")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if !time.Now().Before(leaf.NotAfter) {
		return tls.Certificate{}, "", errors.New("passport: the certificate has expired")
	}
	cert.Leaf = leaf
	return cert, CertFingerprint(cert.Certificate[0]), nil
}

// LoadOrCreateTLSCert returns the self-signed ECDSA P-256 certificate stored
// at certPath and keyPath, creating both on first use, and the certificate's
// fingerprint ("sha256:<hex>"). The fingerprint is what clients pin, so the
// certificate is kept for as long as it is valid; one that expired or cannot
// be read is replaced, which changes the fingerprint.
func LoadOrCreateTLSCert(certPath, keyPath, commonName string) (tls.Certificate, string, error) {
	certPath, keyPath = strings.TrimSpace(certPath), strings.TrimSpace(keyPath)
	if certPath == "" || keyPath == "" {
		return tls.Certificate{}, "", errors.New("passport: certificate and key paths are required")
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	if cert, fp, err := loadTLSCert(certPath, keyPath); err == nil {
		return cert, fp, nil
	}

	commonName = strings.TrimSpace(commonName)
	if commonName == "" {
		commonName = "Agent Lite"
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName, Organization: []string{"Agent Lite"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(tlsCertLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	// The key first: a certificate without its key is replaced at the next
	// start, a key without its certificate is harmless.
	if err := writeAtomic(keyPath, keyPEM); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := writeAtomic(certPath, certPEM); err != nil {
		return tls.Certificate{}, "", err
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if leaf, perr := x509.ParseCertificate(der); perr == nil {
		cert.Leaf = leaf
	}
	return cert, CertFingerprint(der), nil
}

// PinnedTLSConfig returns a client configuration that trusts exactly one
// certificate: the one whose fingerprint is expectedFP. The chain and the
// host name are not checked, because a self-signed LAN certificate has
// neither a CA nor a stable name; the pin is the whole of the trust. A
// fingerprint that is empty or malformed gives a configuration that refuses
// every server.
func PinnedTLSConfig(expectedFP string) *tls.Config {
	want, ok := NormalizeFingerprint(expectedFP)
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		// The pin below replaces chain and name verification.
		InsecureSkipVerify: true, //nolint:gosec
		// VerifyConnection also runs on resumed sessions, unlike
		// VerifyPeerCertificate.
		VerifyConnection: func(cs tls.ConnectionState) error {
			if !ok {
				return errors.New("passport: no valid TLS fingerprint to pin")
			}
			if len(cs.PeerCertificates) == 0 {
				return errors.New("passport: the server sent no certificate")
			}
			got := CertFingerprint(cs.PeerCertificates[0].Raw)
			if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
				return fmt.Errorf("passport: the server's certificate (%s) is not the pinned one (%s)", got, want)
			}
			return nil
		},
	}
}

// ---------- One port for TLS and plain HTTP ----------

// peekedConn is a connection whose first bytes were read ahead.
type peekedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *peekedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// NetConn returns the connection underneath, for code that sets socket
// options.
func (c *peekedConn) NetConn() net.Conn { return c.Conn }

type sniffListener struct {
	net.Listener
	cfg *tls.Config

	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

// WrapTLSListener makes ln serve TLS and plain connections on the same port.
// It looks at the first byte of each connection: 0x16 starts a TLS handshake
// with cert, anything else is passed on untouched. So http:// keeps working
// for loopback, browsers and older clients, while https:// and wss:// reach
// the same address. Accept returns a *tls.Conn for TLS connections, which is
// how net/http knows to fill Request.TLS.
//
// The first byte is awaited in the background, so one silent connection does
// not hold up the others; a connection that sends nothing for ten seconds is
// closed.
func WrapTLSListener(ln net.Listener, cert tls.Certificate) net.Listener {
	l := &sniffListener{
		Listener: ln,
		cfg: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
			NextProtos:   []string{"http/1.1"},
		},
		conns: make(chan net.Conn),
		done:  make(chan struct{}),
	}
	go l.acceptLoop()
	return l
}

func (l *sniffListener) acceptLoop() {
	var delay time.Duration
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			select {
			case <-l.done:
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				_ = l.Close()
				return
			}
			// Out of file descriptors and the like: wait and try again, as
			// net/http does.
			if delay == 0 {
				delay = 5 * time.Millisecond
			} else if delay *= 2; delay > time.Second {
				delay = time.Second
			}
			select {
			case <-l.done:
				return
			case <-time.After(delay):
			}
			continue
		}
		delay = 0
		go l.sniff(c)
	}
}

func (l *sniffListener) sniff(c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(sniffTimeout))
	br := bufio.NewReader(c)
	first, err := br.Peek(1)
	if err != nil {
		_ = c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	var out net.Conn = &peekedConn{Conn: c, r: br}
	if first[0] == tlsRecordHandshake {
		out = tls.Server(out, l.cfg)
	}
	select {
	case l.conns <- out:
	case <-l.done:
		_ = c.Close()
	}
}

func (l *sniffListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *sniffListener) Close() error {
	var err error
	l.once.Do(func() {
		close(l.done)
		err = l.Listener.Close()
	})
	return err
}
