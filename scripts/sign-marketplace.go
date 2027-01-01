//go:build ignore

// sign-marketplace generates Ed25519 publisher keys and signs .almod releases
// in a static Agent Lite marketplace index.json.
//
// Usage:
//   go run ./scripts/sign-marketplace.go -keygen -key ~/.agent_lite/keys/marketplace-official-ed25519.key
//   go run ./scripts/sign-marketplace.go -sign -index ./marketplace/index.json -key ~/.agent_lite/keys/marketplace-official-ed25519.key
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func canonicalSignPayload(modID, version, sha256Hex string) []byte {
	return []byte("agentlite-almod-v1:" + strings.TrimSpace(modID) + "@" + strings.TrimSpace(version) + ":" + strings.ToLower(strings.TrimSpace(sha256Hex)))
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func loadOrCreateKey(path string, create bool) (ed25519.PrivateKey, error) {
	path = expandHome(path)
	if raw, err := os.ReadFile(path); err == nil {
		seedOrPriv, derr := hex.DecodeString(strings.TrimSpace(string(raw)))
		if derr != nil {
			return nil, fmt.Errorf("invalid hex key %s: %w", path, derr)
		}
		switch len(seedOrPriv) {
		case ed25519.SeedSize:
			return ed25519.NewKeyFromSeed(seedOrPriv), nil
		case ed25519.PrivateKeySize:
			return ed25519.PrivateKey(seedOrPriv), nil
		default:
			return nil, fmt.Errorf("unexpected Ed25519 key length %d", len(seedOrPriv))
		}
	} else if !create {
		return nil, err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(priv.Seed())+"\n"), 0o600); err != nil {
		return nil, err
	}
	_ = pub
	return priv, nil
}

func main() {
	keygen := flag.Bool("keygen", false, "generate Ed25519 keypair if missing and print public key hex")
	sign := flag.Bool("sign", false, "sign all releases in -index using -key")
	keyPath := flag.String("key", "~/.agent_lite/keys/marketplace-official-ed25519.key", "path to Ed25519 private key (outside git repo)")
	indexPath := flag.String("index", "./marketplace/index.json", "path to marketplace index.json")
	flag.Parse()

	if !*keygen && !*sign {
		fmt.Fprintln(os.Stderr, "specify -keygen and/or -sign")
		os.Exit(2)
	}
	priv, err := loadOrCreateKey(*keyPath, *keygen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "key error: %v\n", err)
		os.Exit(1)
	}
	pubHex := hex.EncodeToString(priv.Public().(ed25519.PublicKey))
	if *keygen {
		fmt.Printf("Ed25519 Public Key: %s\n", pubHex)
	}
	if !*sign {
		return
	}

	idxFile := expandHome(*indexPath)
	raw, err := os.ReadFile(idxFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read index: %v\n", err)
		os.Exit(1)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		fmt.Fprintf(os.Stderr, "parse index: %v\n", err)
		os.Exit(1)
	}
	doc["public_key"] = pubHex
	mods, _ := doc["modules"].([]any)
	baseDir := filepath.Dir(idxFile)
	signedCount := 0
	for _, item := range mods {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		modID, _ := m["id"].(string)
		if modID == "" {
			continue
		}
		m["public_key"] = pubHex
		rels, _ := m["releases"].([]any)
		for _, rItem := range rels {
			rel, ok := rItem.(map[string]any)
			if !ok {
				continue
			}
			ver, _ := rel["version"].(string)
			sum, _ := rel["sha256"].(string)
			// If a local archive candidate exists under baseDir, verify/populate sha256 & size_bytes.
			var localCandidates []string
			if dl, _ := rel["download_url"].(string); strings.HasPrefix(dl, "./") {
				localCandidates = append(localCandidates, filepath.Join(baseDir, filepath.FromSlash(dl)))
			}
			if fbs, ok := rel["fallback_urls"].([]any); ok {
				for _, fb := range fbs {
					if s, _ := fb.(string); strings.HasPrefix(s, "./") {
						localCandidates = append(localCandidates, filepath.Join(baseDir, filepath.FromSlash(s)))
					}
				}
			}
			for _, cand := range localCandidates {
				if pkgBytes, err := os.ReadFile(cand); err == nil {
					actualSum := fmt.Sprintf("%x", sha256.Sum256(pkgBytes))
					if sum != "" && !strings.EqualFold(sum, actualSum) {
						fmt.Fprintf(os.Stderr, "SHA256 mismatch for %s@%s (%s): index=%s actual=%s\n", modID, ver, cand, sum, actualSum)
						os.Exit(1)
					}
					sum = actualSum
					rel["sha256"] = sum
					rel["size_bytes"] = len(pkgBytes)
					break
				}
			}
			if ver == "" || len(sum) != 64 {
				fmt.Fprintf(os.Stderr, "skip %s@%s: missing version or 64-char sha256\n", modID, ver)
				continue
			}
			sig := ed25519.Sign(priv, canonicalSignPayload(modID, ver, sum))
			rel["signature"] = hex.EncodeToString(sig)
			rel["public_key"] = pubHex
			signedCount++
		}
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "marshal index: %v\n", err)
		os.Exit(1)
	}
	out = append(out, '\n')
	if err := os.WriteFile(idxFile, out, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write index: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Signed %d release(s) in %s with public key %s\n", signedCount, idxFile, pubHex)
}
