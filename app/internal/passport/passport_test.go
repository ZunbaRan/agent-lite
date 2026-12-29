package passport

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLoadOrCreateIsStableAndPrivate(t *testing.T) {
	dir := t.TempDir()
	p1, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	if !ValidPersonID(p1.PersonID) {
		t.Fatalf("person id %q does not have the p-<16 base32> shape", p1.PersonID)
	}
	if p1.Onboarded {
		t.Fatalf("a passport nobody confirmed must not be onboarded")
	}
	if !strings.HasPrefix(p1.DeviceID, "d-") || p1.DeviceCert == "" || p1.AvatarColor == "" {
		t.Fatalf("incomplete passport: %+v", p1)
	}
	if h, ok := NormalizeHandle(p1.PreferredHandle); !ok || h != p1.PreferredHandle {
		t.Fatalf("prefilled handle %q is not a valid handle", p1.PreferredHandle)
	}
	fi, err := os.Stat(filepath.Join(dir, File))
	if err != nil {
		t.Fatalf("passport file: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("passport holds private keys and must be 0600, got %04o", fi.Mode().Perm())
	}

	p2, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("second LoadOrCreate: %v", err)
	}
	if p2.PersonID != p1.PersonID || p2.DevicePub != p1.DevicePub || p2.DeviceCert != p1.DeviceCert {
		t.Fatalf("the passport changed between two loads")
	}

	other, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatalf("LoadOrCreate in another directory: %v", err)
	}
	if other.PersonID == p1.PersonID {
		t.Fatalf("two fresh passports share a person id")
	}
	if _, err := LoadOrCreate("  "); err == nil {
		t.Fatalf("an empty data directory must be refused")
	}
}

func TestCorruptPassportIsNeverReplaced(t *testing.T) {
	dir := t.TempDir()
	p, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	file := filepath.Join(dir, File)

	// Somebody else's person id on these keys.
	forged := *p
	forged.PersonID = "p-aaaaaaaaaaaaaaaa"
	raw, _ := json.Marshal(forged)
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreate(dir); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a passport whose person id does not match its key: want ErrInvalid, got %v", err)
	}

	if err := os.WriteFile(file, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreate(dir); err == nil {
		t.Fatalf("an unreadable passport must be an error, not a new identity")
	}
	if left, _ := os.ReadFile(file); string(left) != "{not json" {
		t.Fatalf("the unreadable passport was overwritten")
	}
	if _, err := SaveProfile(dir, "Leo", "leo", ""); err == nil {
		t.Fatalf("SaveProfile must not replace an unreadable passport either")
	}
}

func TestSaveProfile(t *testing.T) {
	dir := t.TempDir()
	first, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := SaveProfile(dir, "  张伟  ", "", "#a1b2c3")
	if err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	if !p.Onboarded || p.DisplayName != "张伟" || p.PreferredHandle != "zhangwei" || p.AvatarColor != "#A1B2C3" {
		t.Fatalf("unexpected profile: %+v", p)
	}
	if p.PersonID != first.PersonID || p.DeviceCert != first.DeviceCert {
		t.Fatalf("saving the profile changed the identity")
	}
	again, err := LoadOrCreate(dir)
	if err != nil || !again.Onboarded || again.PreferredHandle != "zhangwei" {
		t.Fatalf("the profile was not stored: %v %+v", err, again)
	}

	p, err = SaveProfile(dir, "Leo", "@Leo_H", "")
	if err != nil || p.PreferredHandle != "leo_h" || p.AvatarColor != "#A1B2C3" {
		t.Fatalf("an explicit handle is normalized and an empty color kept: %v %+v", err, p)
	}
	for name, args := range map[string][3]string{
		"empty name":   {"   ", "leo", ""},
		"bad handle":   {"Leo", "l", ""},
		"handle chars": {"Leo", "leo-h", ""},
		"bad color":    {"Leo", "leo", "blue"},
	} {
		if _, err := SaveProfile(dir, args[0], args[1], args[2]); err == nil {
			t.Fatalf("%s: SaveProfile must refuse %v", name, args)
		}
	}
	if kept, _ := LoadOrCreate(dir); kept.PreferredHandle != "leo_h" {
		t.Fatalf("a refused profile changed the passport: %+v", kept)
	}
}

func TestDeriveHandle(t *testing.T) {
	for in, want := range map[string]string{
		// The ASCII path is the team server's own, byte for byte.
		"Mia":                    "mia",
		"Leo":                    "leo",
		"  Leo  Huang ":          "leo_huang",
		"Ada.Lovelace-99":        "ada_lovelace_99",
		"__x__":                  "user",
		"":                       "user",
		"!!!":                    "user",
		"a":                      "user",
		"ab":                     "ab",
		"A Very Long Display Name Indeed": "a_very_long_display_name",
		"abcdefghijklmnopqrstuvwx_yz":     "abcdefghijklmnopqrstuvwx",
		"Zoë":                    "zo",
		// Chinese names become pinyin.
		"张伟":      "zhangwei",
		"王芳":      "wangfang",
		"欧阳娜娜":    "ouyangnana",
		"Leo 张":   "leo_zhang",
		"曾小贤":     "zengxiaoxian",
		"吕布":      "lvbu",
		"单田芳":     "shantianfang",
		"小明 2":    "xiaoming_2",
		"诸葛孔明诸葛孔明诸葛孔明": "zhugekongmingzhugekongmi",
		// A character the table does not know separates words.
		"𠀀𠀁": "user",
	} {
		if got := DeriveHandle(in); got != want {
			t.Errorf("DeriveHandle(%q) = %q, want %q", in, got, want)
		}
	}
	for _, name := range []string{"张伟", "Leo 张", "诸葛孔明诸葛孔明诸葛孔明", "A Very Long Display Name Indeed"} {
		if h := DeriveHandle(name); !handleRE.MatchString(h) {
			t.Errorf("DeriveHandle(%q) = %q is not a valid handle", name, h)
		}
	}
	if Pinyin('张') != "zhang" || Pinyin('x') != "" {
		t.Fatalf("Pinyin lookup is off")
	}
}

func TestChallengeSignAndVerify(t *testing.T) {
	p, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const nonce, server, fp = "n-123.abc", "01SERVER", "sha256:aa"
	sig, err := p.SignChallenge(nonce, server, fp, PurposeRedeem)
	if err != nil {
		t.Fatalf("SignChallenge: %v", err)
	}
	if err := VerifyChallenge(p.DevicePub, p.DeviceCert, p.PersonID, nonce, server, fp, PurposeRedeem, sig); err != nil {
		t.Fatalf("a correct signature must verify: %v", err)
	}

	other, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	otherSig, _ := other.SignChallenge(nonce, server, fp, PurposeRedeem)

	for name, tc := range map[string]struct {
		pub, cert, person, nonce, server, fp, purpose, sig string
	}{
		"another nonce":         {p.DevicePub, p.DeviceCert, p.PersonID, "n-124.abc", server, fp, PurposeRedeem, sig},
		"another server":        {p.DevicePub, p.DeviceCert, p.PersonID, nonce, "02SERVER", fp, PurposeRedeem, sig},
		"another certificate":   {p.DevicePub, p.DeviceCert, p.PersonID, nonce, server, "sha256:bb", PurposeRedeem, sig},
		"plain http replay":     {p.DevicePub, p.DeviceCert, p.PersonID, nonce, server, "", PurposeRedeem, sig},
		"another purpose":       {p.DevicePub, p.DeviceCert, p.PersonID, nonce, server, fp, PurposeKnock, sig},
		"another person id":     {p.DevicePub, p.DeviceCert, other.PersonID, nonce, server, fp, PurposeRedeem, sig},
		"stolen person id":      {other.DevicePub, other.DeviceCert, p.PersonID, nonce, server, fp, PurposeRedeem, otherSig},
		"another device key":    {other.DevicePub, p.DeviceCert, p.PersonID, nonce, server, fp, PurposeRedeem, otherSig},
		"another signature":     {p.DevicePub, p.DeviceCert, p.PersonID, nonce, server, fp, PurposeRedeem, otherSig},
		"empty signature":       {p.DevicePub, p.DeviceCert, p.PersonID, nonce, server, fp, PurposeRedeem, ""},
		"empty nonce":           {p.DevicePub, p.DeviceCert, p.PersonID, "", server, fp, PurposeRedeem, sig},
		"garbage certificate":   {p.DevicePub, "bm90IGEgY2VydA==", p.PersonID, nonce, server, fp, PurposeRedeem, sig},
		"field boundary shift":  {p.DevicePub, p.DeviceCert, p.PersonID, nonce + "\n", server, fp, PurposeRedeem, sig},
	} {
		if err := VerifyChallenge(tc.pub, tc.cert, tc.person, tc.nonce, tc.server, tc.fp, tc.purpose, tc.sig); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}

	// A certificate that claims somebody else's person id for one's own keys.
	info, err := VerifyDeviceCert(p.DeviceCert)
	if err != nil || info.PersonID != p.PersonID || info.DeviceID != p.DeviceID {
		t.Fatalf("VerifyDeviceCert: %v %+v", err, info)
	}
	if _, err := p.SignChallenge("", server, fp, PurposeRedeem); err == nil {
		t.Fatalf("signing an empty nonce must fail")
	}
}

func TestBindDeviceReissuesCertificate(t *testing.T) {
	dir := t.TempDir()
	p, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := BindDevice(dir, "d-EXISTING0001", "Leo-MBP")
	if err != nil {
		t.Fatalf("BindDevice: %v", err)
	}
	if bound.DeviceID != "d-EXISTING0001" || bound.DeviceName != "Leo-MBP" || bound.DevicePub != p.DevicePub || bound.PersonID != p.PersonID {
		t.Fatalf("unexpected bound passport: %+v", bound)
	}
	info, err := VerifyDeviceCert(bound.DeviceCert)
	if err != nil || info.DeviceID != "d-EXISTING0001" {
		t.Fatalf("the certificate must name the new device id: %v %+v", err, info)
	}
	sig, err := bound.SignChallenge("n", "s", "", PurposeRedeem)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyChallenge(bound.DevicePub, bound.DeviceCert, bound.PersonID, "n", "s", "", PurposeRedeem, sig); err != nil {
		t.Fatalf("the bound passport must still sign: %v", err)
	}
	// The old certificate no longer matches what the device signs.
	if err := VerifyChallenge(bound.DevicePub, p.DeviceCert, bound.PersonID, "n", "s", "", PurposeRedeem, sig); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a signature under the old device id must not verify: %v", err)
	}
	if reloaded, err := LoadOrCreate(dir); err != nil || reloaded.DeviceID != "d-EXISTING0001" {
		t.Fatalf("the binding was not stored: %v", err)
	}
}

func TestTLSCertIsStableAndPinned(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "tls.pem"), filepath.Join(dir, "tls_key.pem")
	cert, fp, err := LoadOrCreateTLSCert(certPath, keyPath, "Studio")
	if err != nil {
		t.Fatalf("LoadOrCreateTLSCert: %v", err)
	}
	if !strings.HasPrefix(fp, "sha256:") || len(fp) != len("sha256:")+64 {
		t.Fatalf("unexpected fingerprint %q", fp)
	}
	if fi, err := os.Stat(keyPath); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("the TLS key must exist with mode 0600: %v", err)
	}
	_, fp2, err := LoadOrCreateTLSCert(certPath, keyPath, "Renamed")
	if err != nil || fp2 != fp {
		t.Fatalf("a second load must keep the certificate: %v %q != %q", err, fp2, fp)
	}
	if got, ok := NormalizeFingerprint(strings.ToUpper(fp)); !ok || got != fp {
		t.Fatalf("NormalizeFingerprint(%q) = %q, %v", strings.ToUpper(fp), got, ok)
	}
	if _, ok := NormalizeFingerprint("sha256:abcd"); ok {
		t.Fatalf("a short fingerprint must be refused")
	}

	// One listener, both protocols.
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := WrapTLSListener(raw, cert)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			_, _ = io.WriteString(w, "tls")
			return
		}
		_, _ = io.WriteString(w, "plain")
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	addr := ln.Addr().String()

	get := func(cli *http.Client, url string) (string, error) {
		resp, err := cli.Get(url)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b), nil
	}
	client := func(cfg *tls.Config) *http.Client {
		return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}}
	}

	if body, err := get(client(nil), "http://"+addr+"/"); err != nil || body != "plain" {
		t.Fatalf("plain HTTP on the wrapped listener: %q %v", body, err)
	}
	if body, err := get(client(PinnedTLSConfig(fp)), "https://"+addr+"/"); err != nil || body != "tls" {
		t.Fatalf("pinned HTTPS on the same port: %q %v", body, err)
	}
	wrong := "sha256:" + strings.Repeat("0", 64)
	if _, err := get(client(PinnedTLSConfig(wrong)), "https://"+addr+"/"); err == nil {
		t.Fatalf("a wrong pin must refuse the server")
	}
	if _, err := get(client(PinnedTLSConfig("")), "https://"+addr+"/"); err == nil {
		t.Fatalf("an empty pin must refuse every server")
	}
	if _, err := get(client(nil), "https://"+addr+"/"); err == nil {
		t.Fatalf("a self-signed certificate must not pass ordinary verification")
	}

	// A connection that says nothing does not block the others.
	idle, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	if body, err := get(client(nil), "http://"+addr+"/"); err != nil || body != "plain" {
		t.Fatalf("a silent connection held up the listener: %q %v", body, err)
	}

	// A certificate that cannot be read is replaced, with a new fingerprint.
	if err := os.WriteFile(certPath, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, fp3, err := LoadOrCreateTLSCert(certPath, keyPath, "Studio")
	if err != nil || fp3 == fp {
		t.Fatalf("an unreadable certificate must be replaced: %v", err)
	}

	if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Close: %v", err)
	}
	if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Accept after Close: want net.ErrClosed, got %v", err)
	}
}
