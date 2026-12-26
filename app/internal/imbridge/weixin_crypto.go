package imbridge

import (
	"crypto/aes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
)

// AES-128-ECB with PKCS7 is what WeChat's CDN stores media under, each file
// with its own random key. Adapted from Alma (server-go/internal/weixinbot/
// api.go). MIT License, Copyright (c) 2025-2026 yetone.

var hex32RE = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)

// parseWeixinAESKey reads a media key in any of its three spellings: hex,
// base64 of the 16 bytes, or base64 of the hex.
func parseWeixinAESKey(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if hex32RE.MatchString(raw) {
		return hex.DecodeString(raw)
	}
	s := strings.TrimRight(strings.NewReplacer("-", "+", "_", "/").Replace(raw), "=")
	d, err := base64.RawStdEncoding.DecodeString(s)
	switch {
	case err != nil:
	case len(d) == aes.BlockSize:
		return d, nil
	case hex32RE.Match(d):
		return hex.DecodeString(string(d))
	}
	return nil, errors.New("unreadable media key") // without the key itself
}

func encryptAESECB(plain, key []byte) ([]byte, error) {
	c, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	buf := make([]byte, len(plain)+pad)
	copy(buf, plain)
	for i := len(plain); i < len(buf); i++ {
		buf[i] = byte(pad)
	}
	for i := 0; i < len(buf); i += aes.BlockSize {
		c.Encrypt(buf[i:i+aes.BlockSize], buf[i:i+aes.BlockSize])
	}
	return buf, nil
}

func decryptAESECB(ct, key []byte) ([]byte, error) {
	c, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("bad ciphertext length")
	}
	out := make([]byte, len(ct))
	for i := 0; i < len(ct); i += aes.BlockSize {
		c.Decrypt(out[i:i+aes.BlockSize], ct[i:i+aes.BlockSize])
	}
	return unpadPKCS7(out)
}
