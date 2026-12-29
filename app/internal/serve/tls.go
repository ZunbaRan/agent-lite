package serve

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/passport"
)

// TLS on the server's one port, and the challenge a passport signs.
//
// The listener answers both plain HTTP and TLS (passport.WrapTLSListener
// looks at the first byte of a connection). Browsers and older clients keep
// using http://; a native client that knows the server's fingerprint dials
// https:// and pins it (passport.PinnedTLSConfig). The certificate is
// self-signed and lives in the data directory, so the fingerprint is stable
// for the life of the server.

const (
	tlsCertFile = "server_tls.pem"
	tlsKeyFile  = "server_tls_key.pem"

	// challengeTTL is how long a nonce of GET /v2/info can be signed for.
	challengeTTL = 5 * time.Minute
	// challengeMaxUsed bounds the memory of nonces that were already used.
	challengeMaxUsed = 20000

	challengeDomain = "agentlite-serve-challenge-v1"
	challengeRawLen = 8 + 12 // expiry (unix seconds) + random
	challengeMACLen = 16
)

// loadTLS reads or creates the server's certificate. A server whose
// certificate cannot be made still serves plain HTTP; it then has no
// fingerprint and offers no https:// address.
func (s *Server) loadTLS() {
	cert, fp, err := passport.LoadOrCreateTLSCert(
		filepath.Join(s.dataDir, tlsCertFile),
		filepath.Join(s.dataDir, tlsKeyFile),
		"agent-lite "+s.meta.ServerID,
	)
	if err != nil {
		s.logf("WARNING: no TLS certificate (%v); this server answers plain HTTP only", err)
		return
	}
	s.tlsCert, s.tlsFP = &cert, fp
}

// TLSFingerprint returns the pin of the server's certificate
// ("sha256:<hex>"), or "" when the server has none.
func (s *Server) TLSFingerprint() string { return s.tlsFP }

// tlsCertificate returns the certificate Start wraps the listener with.
func (s *Server) tlsCertificate() (tls.Certificate, bool) {
	if s.tlsCert == nil {
		return tls.Certificate{}, false
	}
	return *s.tlsCert, true
}

func (s *Server) secureURLs(urls []string) []string {
	if s.tlsFP == "" || len(urls) == 0 {
		return nil
	}
	out := make([]string, 0, len(urls))
	for _, u := range urls {
		if rest, ok := strings.CutPrefix(u, "http://"); ok {
			out = append(out, "https://"+rest)
		}
	}
	return out
}

// SecureLANURLs returns LANURLs over TLS: the same addresses with https://.
// A client must pin TLSFingerprint to use them; the certificate is
// self-signed.
func (s *Server) SecureLANURLs() []string { return s.secureURLs(s.LANURLs()) }

// SecureLocalURL returns LocalURL over TLS, or "" when the server has no
// certificate.
func (s *Server) SecureLocalURL() string {
	if u := s.secureURLs([]string{s.LocalURL()}); len(u) == 1 {
		return u[0]
	}
	return ""
}

// ---------- Challenge nonces ----------

// challenger issues the nonces of GET /v2/info. A nonce carries its own
// expiry and a MAC, so issuing one stores nothing; only the nonces that were
// used are remembered, until they expire, so that none is used twice.
type challenger struct {
	secret [32]byte

	mu   sync.Mutex
	used map[string]int64 // nonce → expiry (unix seconds)
}

func newChallenger() (*challenger, error) {
	c := &challenger{used: map[string]int64{}}
	if _, err := rand.Read(c.secret[:]); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *challenger) mac(raw []byte) []byte {
	m := hmac.New(sha256.New, c.secret[:])
	m.Write([]byte(challengeDomain))
	m.Write(raw)
	return m.Sum(nil)[:challengeMACLen]
}

func (c *challenger) issue(now time.Time) string {
	raw := make([]byte, challengeRawLen, challengeRawLen+challengeMACLen)
	binary.BigEndian.PutUint64(raw[:8], uint64(now.Add(challengeTTL).Unix()))
	if _, err := rand.Read(raw[8:]); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(append(raw, c.mac(raw)...))
}

// expiry returns when nonce expires. ok is false for anything this server
// did not issue (since it started) or that has expired.
func (c *challenger) expiry(nonce string, now time.Time) (exp int64, ok bool) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(nonce))
	if err != nil || len(raw) != challengeRawLen+challengeMACLen {
		return 0, false
	}
	if !hmac.Equal(raw[challengeRawLen:], c.mac(raw[:challengeRawLen])) {
		return 0, false
	}
	exp = int64(binary.BigEndian.Uint64(raw[:8]))
	return exp, exp > now.Unix()
}

// valid reports whether nonce could still be consumed.
func (c *challenger) valid(nonce string, now time.Time) bool {
	if _, ok := c.expiry(nonce, now); !ok {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, used := c.used[strings.TrimSpace(nonce)]
	return !used
}

// consume marks nonce as used. It is false when the nonce is not valid or
// was used before.
func (c *challenger) consume(nonce string, now time.Time) bool {
	nonce = strings.TrimSpace(nonce)
	exp, ok := c.expiry(nonce, now)
	if !ok {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, used := c.used[nonce]; used {
		return false
	}
	if len(c.used) >= challengeMaxUsed/2 {
		for n, e := range c.used {
			if e <= now.Unix() {
				delete(c.used, n)
			}
		}
	}
	if len(c.used) >= challengeMaxUsed {
		return false
	}
	c.used[nonce] = exp
	return true
}

// ChallengeNonce returns a fresh nonce for a passport to sign
// (passport.SignChallenge with this server's ID, its TLSFingerprint and
// passport.PurposeRedeem). GET /v2/info carries one.
func (s *Server) ChallengeNonce() string { return s.challenges.issue(s.now()) }

// passportProof is a verified passport challenge: whoever sent the request
// holds the device key that PersonID's root key certified.
type passportProof struct {
	PersonID  string
	DeviceID  string // the device the certificate was issued for
	DevicePub string // base64, as stored in devices.pubkey
}

// verifyRedeemProof checks the passport fields of a redeem request. It
// returns nil when the request carries no signature. A signature that is
// there and wrong is always an error: the caller meant to prove something.
//
// The signature covers this server's TLS fingerprint. A request that came
// over plain HTTP may also have signed "" for it; one that came over TLS may
// not, so a signature made for another certificate cannot be passed on.
func (s *Server) verifyRedeemProof(req control.ServerRedeemRequest, overTLS bool) (*passportProof, error) {
	sig := strings.TrimSpace(req.ChallengeSig)
	if sig == "" {
		return nil, nil
	}
	personID := strings.TrimSpace(req.PersonID)
	pub, cert := strings.TrimSpace(req.DevicePubKey), strings.TrimSpace(req.DeviceCert)
	nonce := strings.TrimSpace(req.ChallengeNonce)
	if personID == "" || pub == "" || cert == "" || nonce == "" {
		return nil, control.ErrInvalidArg("a passport proof needs person_id, device_pubkey, device_cert, challenge_nonce and challenge_sig")
	}
	now := s.now()
	if !s.challenges.valid(nonce, now) {
		return nil, control.ErrUnauthorized("the challenge expired or was already used; read /v2/info again")
	}
	err := passport.VerifyChallenge(pub, cert, personID, nonce, s.meta.ServerID, s.tlsFP, passport.PurposeRedeem, sig)
	if err != nil && !overTLS && s.tlsFP != "" {
		err = passport.VerifyChallenge(pub, cert, personID, nonce, s.meta.ServerID, "", passport.PurposeRedeem, sig)
	}
	if err != nil {
		return nil, control.ErrUnauthorized("passport proof rejected: " + err.Error())
	}
	info, err := passport.VerifyDeviceCert(cert)
	if err != nil {
		return nil, control.ErrUnauthorized("passport proof rejected: " + err.Error())
	}
	if id := strings.TrimSpace(req.DeviceID); id != "" && id != info.DeviceID {
		return nil, control.ErrUnauthorized("passport proof rejected: the certificate is for another device_id")
	}
	if !s.challenges.consume(nonce, now) {
		return nil, control.ErrUnauthorized("the challenge expired or was already used; read /v2/info again")
	}
	return &passportProof{
		PersonID:  info.PersonID,
		DeviceID:  info.DeviceID,
		DevicePub: base64.StdEncoding.EncodeToString(info.DevicePub),
	}, nil
}
