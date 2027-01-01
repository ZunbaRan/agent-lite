package im

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"agentlite/internal/passport"
)

// Contact knocks.
//
// A knock is signed with the knocker's passport. The signature covers a fresh
// X25519 key, carried inside the nonce, and the ID of the host it is meant
// for. On approval the host seals the token it issues to that key, so the
// token is never on the wire in clear and only the knocker can open it.

// Knock states.
const (
	KnockPending  = "pending"
	KnockApproved = "approved"
	KnockDenied   = "denied"
)

const (
	knockClockSkew  = 5 * time.Minute
	knockSealDomain = "agentlite-im-knock-seal-v1"
)

var b64url = base64.RawURLEncoding

// NewKnockRequest makes a knock at the host serverID, signed by pp. Keep the
// key: OpenKnockToken needs it once the knock is approved. The caller may
// fill in Note and the callback fields.
func NewKnockRequest(pp *passport.Passport, serverID string, now time.Time) (ContactKnockRequest, *ecdh.PrivateKey, error) {
	if pp == nil {
		return ContactKnockRequest{}, nil, errors.New("im: a passport is required to knock")
	}
	if strings.TrimSpace(serverID) == "" {
		return ContactKnockRequest{}, nil, errors.New("im: a knock needs the ID of the host it is for")
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return ContactKnockRequest{}, nil, err
	}
	var rnd [12]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return ContactKnockRequest{}, nil, err
	}
	pub := b64url.EncodeToString(key.PublicKey().Bytes())
	nonce := strconv.FormatInt(now.UnixMilli(), 10) + "." + hex.EncodeToString(rnd[:]) + "." + pub
	sig, err := pp.SignChallenge(nonce, serverID, "", passport.PurposeIMKnock)
	if err != nil {
		return ContactKnockRequest{}, nil, err
	}
	return ContactKnockRequest{
		PersonID:        pp.PersonID,
		DeviceID:        pp.DeviceID,
		DevicePub:       pp.DevicePub,
		DeviceCert:      pp.DeviceCert,
		DisplayName:     pp.DisplayName,
		Handle:          pp.PreferredHandle,
		AvatarColor:     pp.AvatarColor,
		EphemeralX25519: pub,
		Nonce:           nonce,
		Sig:             sig,
	}, key, nil
}

// VerifyKnockRequest checks a knock at the host serverID: the shape and age
// of its nonce, that the nonce carries EphemeralX25519, and the passport
// signature. It returns the certified identity; the names in the request are
// only what the knocker says about itself.
func VerifyKnockRequest(req ContactKnockRequest, serverID string, now time.Time) (passport.DeviceCertInfo, error) {
	var none passport.DeviceCertInfo
	parts := strings.Split(req.Nonce, ".")
	if len(parts) != 3 || len(parts[1]) < 16 || len(req.Nonce) > 256 {
		return none, errors.New("malformed knock nonce")
	}
	ms, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return none, errors.New("malformed knock nonce")
	}
	if d := now.Sub(time.UnixMilli(ms)); d > knockClockSkew || d < -knockClockSkew {
		return none, errors.New("the knock is too old, or the two clocks disagree by more than five minutes")
	}
	if parts[2] != req.EphemeralX25519 {
		return none, errors.New("the knock's signature does not cover its key")
	}
	if _, err := x25519Public(req.EphemeralX25519); err != nil {
		return none, err
	}
	if err := passport.VerifyChallenge(req.DevicePub, req.DeviceCert, req.PersonID, req.Nonce, serverID, "", passport.PurposeIMKnock, req.Sig); err != nil {
		return none, err
	}
	return passport.VerifyDeviceCert(req.DeviceCert)
}

// SealKnockToken seals token to the knocker's X25519 key. All values are
// base64url.
func SealKnockToken(knockID, knockerX25519, token string) (hostX25519, sealed, nonce string, err error) {
	peer, err := x25519Public(knockerX25519)
	if err != nil {
		return "", "", "", err
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	aead, err := knockAEAD(key, peer, knockID)
	if err != nil {
		return "", "", "", err
	}
	n := make([]byte, aead.NonceSize())
	if _, err := rand.Read(n); err != nil {
		return "", "", "", err
	}
	box := aead.Seal(nil, n, []byte(token), []byte(knockID))
	return b64url.EncodeToString(key.PublicKey().Bytes()), b64url.EncodeToString(box), b64url.EncodeToString(n), nil
}

// OpenKnockToken opens the token of an approved knock with the key
// NewKnockRequest returned.
func OpenKnockToken(key *ecdh.PrivateKey, rec ContactKnockRecord) (string, error) {
	if key == nil {
		return "", errors.New("im: the key of this knock is missing")
	}
	host, err := x25519Public(rec.HostX25519)
	if err != nil {
		return "", err
	}
	box, err1 := b64url.DecodeString(rec.SealedToken)
	nonce, err2 := b64url.DecodeString(rec.SealNonce)
	if err1 != nil || err2 != nil {
		return "", errors.New("im: the host's answer to the knock is malformed")
	}
	aead, err := knockAEAD(key, host, rec.ID)
	if err != nil {
		return "", err
	}
	if len(nonce) != aead.NonceSize() {
		return "", errors.New("im: the host's answer to the knock is malformed")
	}
	token, err := aead.Open(nil, nonce, box, []byte(rec.ID))
	if err != nil {
		return "", errors.New("im: the token of this knock was sealed for somebody else")
	}
	return string(token), nil
}

func x25519Public(s string) (*ecdh.PublicKey, error) {
	raw, err := b64url.DecodeString(s)
	if err != nil {
		return nil, errors.New("malformed X25519 key")
	}
	pub, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return nil, errors.New("malformed X25519 key")
	}
	return pub, nil
}

// knockAEAD derives the AES-256-GCM cipher both sides of a knock share.
func knockAEAD(key *ecdh.PrivateKey, peer *ecdh.PublicKey, knockID string) (cipher.AEAD, error) {
	shared, err := key.ECDH(peer)
	if err != nil {
		return nil, fmt.Errorf("X25519: %w", err)
	}
	sum := sha256.Sum256(append([]byte(knockSealDomain+"\n"+knockID+"\n"), shared...))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
