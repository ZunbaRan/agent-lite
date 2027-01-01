package modules

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// OfficialMarketplacePublicKeyHex is the pinned Ed25519 public key for official
// Agent Lite Marketplace `.almod` releases. The corresponding private seed is
// stored offline outside the repository.
const OfficialMarketplacePublicKeyHex = "3372b01170cba8d59ac8270f69e36b219b297f2cbf7849529fbd49264f78385b"

const (
	TrustOfficial = "official"
	TrustSigned   = "signed"
	TrustUnsigned = "unsigned"
	TrustInvalid  = "invalid"
)

// CanonicalReleaseSignPayload returns the deterministic byte message signed by
// an Ed25519 publisher key for a specific module ID, version, and SHA-256 digest.
func CanonicalReleaseSignPayload(modID, version, sha256Hex string) []byte {
	return []byte("agentlite-almod-v1:" +
		strings.TrimSpace(modID) + "@" +
		strings.TrimSpace(version) + ":" +
		strings.ToLower(strings.TrimSpace(sha256Hex)))
}

// SignRelease signs a module release tuple with an Ed25519 private key and
// returns the lowercase hex signature.
func SignRelease(priv ed25519.PrivateKey, modID, version, sha256Hex string) string {
	if len(priv) != ed25519.PrivateKeySize {
		return ""
	}
	sig := ed25519.Sign(priv, CanonicalReleaseSignPayload(modID, version, sha256Hex))
	return hex.EncodeToString(sig)
}

// DecodeEd25519PublicKey parses a 32-byte Ed25519 public key from hex or base64.
func DecodeEd25519PublicKey(raw string) (ed25519.PublicKey, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("empty Ed25519 public key")
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
			return ed25519.PublicKey(b), nil
		}
	}
	return nil, fmt.Errorf("invalid Ed25519 public key")
}

// DecodeEd25519Signature parses a 64-byte Ed25519 signature from hex or base64.
func DecodeEd25519Signature(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("empty Ed25519 signature")
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == ed25519.SignatureSize {
		return b, nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == ed25519.SignatureSize {
			return b, nil
		}
	}
	return nil, fmt.Errorf("invalid Ed25519 signature")
}

// VerifyReleaseSignature validates a release's Ed25519 signature against the
// source's pinned public key (if configured) or the release/module publisher key.
func VerifyReleaseSignature(mod MarketplaceModule, rel ReleaseSpec) (string, error) {
	sigRaw := strings.TrimSpace(rel.Signature)
	keyRaw := strings.TrimSpace(mod.SourcePublicKey)
	if keyRaw == "" {
		keyRaw = strings.TrimSpace(rel.PublicKey)
	}
	if keyRaw == "" {
		keyRaw = strings.TrimSpace(mod.PublicKey)
	}
	if sigRaw == "" {
		if mod.SourceRequireSig {
			return TrustInvalid, fmt.Errorf("release %s@%s is missing required Ed25519 signature", mod.ID, rel.Version)
		}
		return TrustUnsigned, nil
	}
	if keyRaw == "" && mod.SourceBuiltin {
		keyRaw = OfficialMarketplacePublicKeyHex
	}
	pub, err := DecodeEd25519PublicKey(keyRaw)
	if err != nil {
		return TrustInvalid, fmt.Errorf("release %s@%s public key: %w", mod.ID, rel.Version, err)
	}
	sig, err := DecodeEd25519Signature(sigRaw)
	if err != nil {
		return TrustInvalid, fmt.Errorf("release %s@%s signature: %w", mod.ID, rel.Version, err)
	}
	if !ed25519.Verify(pub, CanonicalReleaseSignPayload(mod.ID, rel.Version, rel.SHA256), sig) {
		return TrustInvalid, fmt.Errorf("Ed25519 signature verification failed for %s@%s", mod.ID, rel.Version)
	}
	if officialPub, oerr := DecodeEd25519PublicKey(OfficialMarketplacePublicKeyHex); oerr == nil && bytes.Equal(pub, officialPub) {
		return TrustOfficial, nil
	}
	return TrustSigned, nil
}
