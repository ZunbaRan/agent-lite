// Package passport is the local identity of one person on one device.
//
// A person owns an Ed25519 user root key; PersonID is derived from its public
// half, so nobody can claim a PersonID without that key. Each device has its
// own Ed25519 key and a device certificate: the user root key's signature
// over the device key. A server that knows a PersonID can therefore check
// that a device speaks for that person, by verifying the certificate and then
// a challenge the device key signed.
//
// The package is a leaf: it imports the standard library only, so that
// serve, a2a, project and langateway can all use it.
package passport

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// File is the name of the passport inside a data directory.
const File = "passport.json"

// Purposes of a signed challenge. A signature made for one purpose never
// verifies for another.
const (
	PurposeRedeem  = "redeem"    // POST /v2/auth/redeem
	PurposeKnock   = "a2a-knock" // POST /a2a/knock
	PurposeIMKnock = "im-knock"  // POST /v2/im/knock
)

const (
	certVersion      = 1
	certDomain       = "agentlite-device-cert-v1"
	challengeDomain  = "agentlite-challenge-v1"
	personIDPrefix   = "p-"
	personIDChars    = 16
	maxDisplayRunes  = 80
	maxFieldBytes    = 512
	defaultAvatarHex = "#5B8DEF"
)

var (
	// ErrInvalid reports a passport, certificate or signature that does not
	// verify.
	ErrInvalid = errors.New("passport: invalid")

	handleRE   = regexp.MustCompile(`^[a-z0-9_]{2,24}$`)
	colorRE    = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	personIDRE = regexp.MustCompile(`^p-[a-z2-7]{16}$`)

	lowerBase32 = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

	fileMu sync.Mutex // one reader-modifier-writer of a passport file at a time
)

// avatarPalette holds the colors a new passport picks from, by PersonID.
var avatarPalette = []string{
	"#5B8DEF", "#E5674F", "#3FA796", "#B97AE0", "#E0A33A",
	"#4FA3D9", "#D9608F", "#6BAF5C", "#8C7BE8", "#D98244",
}

// Passport is the content of <dataDir>/passport.json. Keys and the
// certificate are base64 (standard, padded). The file holds private keys and
// is written with mode 0600.
type Passport struct {
	PersonID     string `json:"person_id"`
	UserRootPub  string `json:"user_root_pub"`
	UserRootPriv string `json:"user_root_priv"`

	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	DevicePub  string `json:"device_pub"`
	DevicePriv string `json:"device_priv"`
	DeviceCert string `json:"device_cert"`

	DisplayName     string `json:"display_name"`
	PreferredHandle string `json:"preferred_handle"`
	AvatarColor     string `json:"avatar_color"`
	// Onboarded is false while DisplayName and PreferredHandle are only the
	// guesses made from the OS account; SaveProfile sets it.
	Onboarded bool `json:"onboarded"`

	CreatedAt time.Time `json:"created_at"`
}

// DeviceCertInfo is a verified device certificate.
type DeviceCertInfo struct {
	PersonID    string
	UserRootPub ed25519.PublicKey
	DeviceID    string
	DevicePub   ed25519.PublicKey
	IssuedAt    time.Time
}

type deviceCertWire struct {
	V         int    `json:"v"`
	PersonID  string `json:"person_id"`
	RootPub   string `json:"root_pub"`
	DeviceID  string `json:"device_id"`
	DevicePub string `json:"device_pub"`
	IssuedAt  int64  `json:"issued_at"`
	Sig       string `json:"sig"`
}

// PersonIDFor derives the PersonID of a user root public key: "p-" followed
// by the first 16 lowercase base32 characters of its SHA-256.
func PersonIDFor(rootPub ed25519.PublicKey) string {
	sum := sha256.Sum256(rootPub)
	return personIDPrefix + lowerBase32.EncodeToString(sum[:])[:personIDChars]
}

// ValidPersonID reports whether s has the shape of a PersonID.
func ValidPersonID(s string) bool { return personIDRE.MatchString(s) }

// frame joins fields so that no two different lists give the same bytes: each
// field is written as its length, a colon and its bytes.
func frame(domain string, fields ...string) []byte {
	var sb strings.Builder
	sb.WriteString(domain)
	sb.WriteByte('\n')
	for _, f := range fields {
		sb.WriteString(strconv.Itoa(len(f)))
		sb.WriteByte(':')
		sb.WriteString(f)
		sb.WriteByte('\n')
	}
	return []byte(sb.String())
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func unb64(s string, wantLen int, what string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, fmt.Errorf("%w: %s is missing", ErrInvalid, what)
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not base64", ErrInvalid, what)
	}
	if wantLen > 0 && len(raw) != wantLen {
		return nil, fmt.Errorf("%w: %s has the wrong length", ErrInvalid, what)
	}
	return raw, nil
}

func certMessage(personID, rootPub, deviceID, devicePub string, issuedAt int64) []byte {
	return frame(certDomain, personID, rootPub, deviceID, devicePub, strconv.FormatInt(issuedAt, 10))
}

func issueCert(rootPriv ed25519.PrivateKey, personID, deviceID string, devicePub ed25519.PublicKey, now time.Time) (string, error) {
	rootPub, ok := rootPriv.Public().(ed25519.PublicKey)
	if !ok {
		return "", fmt.Errorf("%w: user root key", ErrInvalid)
	}
	w := deviceCertWire{
		V:         certVersion,
		PersonID:  personID,
		RootPub:   b64(rootPub),
		DeviceID:  deviceID,
		DevicePub: b64(devicePub),
		IssuedAt:  now.Unix(),
	}
	w.Sig = b64(ed25519.Sign(rootPriv, certMessage(w.PersonID, w.RootPub, w.DeviceID, w.DevicePub, w.IssuedAt)))
	raw, err := json.Marshal(w)
	if err != nil {
		return "", err
	}
	return b64(raw), nil
}

// VerifyDeviceCert checks a device certificate: its PersonID is the one its
// user root key gives, and that key signed the device key. It says nothing
// about who presents the certificate; VerifyChallenge does.
func VerifyDeviceCert(certB64 string) (DeviceCertInfo, error) {
	raw, err := unb64(certB64, 0, "device certificate")
	if err != nil {
		return DeviceCertInfo{}, err
	}
	if len(raw) > 4096 {
		return DeviceCertInfo{}, fmt.Errorf("%w: device certificate is too large", ErrInvalid)
	}
	var w deviceCertWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return DeviceCertInfo{}, fmt.Errorf("%w: device certificate is not readable", ErrInvalid)
	}
	if w.V != certVersion {
		return DeviceCertInfo{}, fmt.Errorf("%w: device certificate version %d is not supported", ErrInvalid, w.V)
	}
	rootPub, err := unb64(w.RootPub, ed25519.PublicKeySize, "user root key")
	if err != nil {
		return DeviceCertInfo{}, err
	}
	devicePub, err := unb64(w.DevicePub, ed25519.PublicKeySize, "device key")
	if err != nil {
		return DeviceCertInfo{}, err
	}
	sig, err := unb64(w.Sig, ed25519.SignatureSize, "certificate signature")
	if err != nil {
		return DeviceCertInfo{}, err
	}
	if w.PersonID != PersonIDFor(rootPub) {
		return DeviceCertInfo{}, fmt.Errorf("%w: person_id does not belong to the user root key", ErrInvalid)
	}
	if strings.TrimSpace(w.DeviceID) == "" || len(w.DeviceID) > 64 {
		return DeviceCertInfo{}, fmt.Errorf("%w: device certificate has no device_id", ErrInvalid)
	}
	if !ed25519.Verify(rootPub, certMessage(w.PersonID, w.RootPub, w.DeviceID, w.DevicePub, w.IssuedAt), sig) {
		return DeviceCertInfo{}, fmt.Errorf("%w: device certificate signature", ErrInvalid)
	}
	return DeviceCertInfo{
		PersonID:    w.PersonID,
		UserRootPub: rootPub,
		DeviceID:    w.DeviceID,
		DevicePub:   devicePub,
		IssuedAt:    time.Unix(w.IssuedAt, 0).UTC(),
	}, nil
}

func challengeMessage(personID, deviceID, nonce, serverID, tlsFP, purpose string) []byte {
	return frame(challengeDomain, purpose, serverID, tlsFP, nonce, personID, deviceID)
}

func checkChallengeFields(nonce, serverID, tlsFP, purpose string) error {
	if strings.TrimSpace(nonce) == "" {
		return fmt.Errorf("%w: challenge nonce is missing", ErrInvalid)
	}
	if strings.TrimSpace(purpose) == "" {
		return fmt.Errorf("%w: challenge purpose is missing", ErrInvalid)
	}
	for _, f := range []string{nonce, serverID, tlsFP, purpose} {
		if len(f) > maxFieldBytes*8 {
			return fmt.Errorf("%w: challenge field is too long", ErrInvalid)
		}
	}
	return nil
}

// SignChallenge signs a server's nonce with the device key. The signature
// also covers the server's ID, its TLS fingerprint ("" over plain HTTP) and
// the purpose, so it cannot be replayed to another server, through another
// certificate, or for another action. It returns the signature in base64.
func (p *Passport) SignChallenge(nonce, serverID, tlsFP, purpose string) (string, error) {
	if p == nil {
		return "", fmt.Errorf("%w: no passport", ErrInvalid)
	}
	if err := checkChallengeFields(nonce, serverID, tlsFP, purpose); err != nil {
		return "", err
	}
	priv, err := unb64(p.DevicePriv, ed25519.PrivateKeySize, "device private key")
	if err != nil {
		return "", err
	}
	msg := challengeMessage(p.PersonID, p.DeviceID, nonce, serverID, tlsFP, purpose)
	return b64(ed25519.Sign(ed25519.PrivateKey(priv), msg)), nil
}

// VerifyChallenge checks that the holder of the device key pubB64, certified
// by certB64 for personID, signed this challenge. Every argument must be the
// value the verifier itself expects: the nonce it issued, its own server ID
// and TLS fingerprint, and the purpose of the request.
func VerifyChallenge(pubB64, certB64, personID, nonce, serverID, tlsFP, purpose, sigB64 string) error {
	if err := checkChallengeFields(nonce, serverID, tlsFP, purpose); err != nil {
		return err
	}
	info, err := VerifyDeviceCert(certB64)
	if err != nil {
		return err
	}
	if !ValidPersonID(personID) || info.PersonID != personID {
		return fmt.Errorf("%w: the certificate belongs to another person", ErrInvalid)
	}
	pub, err := unb64(pubB64, ed25519.PublicKeySize, "device key")
	if err != nil {
		return err
	}
	if !ed25519.PublicKey(pub).Equal(info.DevicePub) {
		return fmt.Errorf("%w: the certificate is for another device key", ErrInvalid)
	}
	sig, err := unb64(sigB64, ed25519.SignatureSize, "challenge signature")
	if err != nil {
		return err
	}
	if !ed25519.Verify(info.DevicePub, challengeMessage(info.PersonID, info.DeviceID, nonce, serverID, tlsFP, purpose), sig) {
		return fmt.Errorf("%w: challenge signature", ErrInvalid)
	}
	return nil
}

// ---------- The file ----------

func newDeviceID(now time.Time) string {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	out := make([]byte, 26)
	ms := uint64(now.UnixMilli())
	for i := 9; i >= 0; i-- {
		out[i] = alphabet[ms&31]
		ms >>= 5
	}
	var rnd [16]byte
	_, _ = rand.Read(rnd[:])
	for i := 0; i < 16; i++ {
		out[10+i] = alphabet[rnd[i]&31]
	}
	return "d-" + string(out)
}

func clip(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

// osIdentity guesses a display name and a login from the OS account.
func osIdentity() (display, login string) {
	if u, err := user.Current(); err == nil && u != nil {
		display = strings.TrimSpace(u.Name)
		login = strings.TrimSpace(u.Username)
		// Windows reports DOMAIN\user.
		if i := strings.LastIndexAny(login, `\/`); i >= 0 {
			login = login[i+1:]
		}
	}
	if login == "" {
		login = strings.TrimSpace(os.Getenv("USER"))
	}
	if login == "" {
		login = strings.TrimSpace(os.Getenv("USERNAME"))
	}
	if display == "" {
		display = login
	}
	return clip(display, maxDisplayRunes), login
}

func defaultAvatar(personID string) string {
	if personID == "" {
		return defaultAvatarHex
	}
	sum := sha256.Sum256([]byte(personID))
	return avatarPalette[int(sum[0])%len(avatarPalette)]
}

func create(now time.Time) (*Passport, error) {
	rootPub, rootPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	devPub, devPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	p := &Passport{
		PersonID:     PersonIDFor(rootPub),
		UserRootPub:  b64(rootPub),
		UserRootPriv: b64(rootPriv),
		DeviceID:     newDeviceID(now),
		DevicePub:    b64(devPub),
		DevicePriv:   b64(devPriv),
		CreatedAt:    now.UTC().Truncate(time.Second),
	}
	if host, herr := os.Hostname(); herr == nil {
		p.DeviceName = clip(host, maxDisplayRunes)
	}
	if p.DeviceName == "" {
		p.DeviceName = "device"
	}
	if p.DeviceCert, err = issueCert(rootPriv, p.PersonID, p.DeviceID, devPub, now); err != nil {
		return nil, err
	}
	display, login := osIdentity()
	p.DisplayName = display
	p.PreferredHandle = DeriveHandle(display)
	if p.PreferredHandle == "user" && login != "" {
		p.PreferredHandle = DeriveHandle(login)
	}
	p.AvatarColor = defaultAvatar(p.PersonID)
	return p, nil
}

// validate checks that the stored keys belong together.
func (p *Passport) validate() error {
	rootPub, err := unb64(p.UserRootPub, ed25519.PublicKeySize, "user root key")
	if err != nil {
		return err
	}
	rootPriv, err := unb64(p.UserRootPriv, ed25519.PrivateKeySize, "user root private key")
	if err != nil {
		return err
	}
	if pub, ok := ed25519.PrivateKey(rootPriv).Public().(ed25519.PublicKey); !ok || !pub.Equal(ed25519.PublicKey(rootPub)) {
		return fmt.Errorf("%w: the user root keys do not match", ErrInvalid)
	}
	if p.PersonID != PersonIDFor(rootPub) {
		return fmt.Errorf("%w: person_id does not belong to the user root key", ErrInvalid)
	}
	devPub, err := unb64(p.DevicePub, ed25519.PublicKeySize, "device key")
	if err != nil {
		return err
	}
	devPriv, err := unb64(p.DevicePriv, ed25519.PrivateKeySize, "device private key")
	if err != nil {
		return err
	}
	if pub, ok := ed25519.PrivateKey(devPriv).Public().(ed25519.PublicKey); !ok || !pub.Equal(ed25519.PublicKey(devPub)) {
		return fmt.Errorf("%w: the device keys do not match", ErrInvalid)
	}
	info, err := VerifyDeviceCert(p.DeviceCert)
	if err != nil {
		return err
	}
	if info.PersonID != p.PersonID || info.DeviceID != p.DeviceID || !info.DevicePub.Equal(ed25519.PublicKey(devPub)) {
		return fmt.Errorf("%w: the device certificate is for another device", ErrInvalid)
	}
	return nil
}

func path(dataDir string) (string, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return "", errors.New("passport: a data directory is required")
	}
	return filepath.Join(dataDir, File), nil
}

// writeAtomic writes data to p with mode 0600 through a temporary file in the
// same directory, so a crash leaves either the old file or the new one.
func writeAtomic(p string, data []byte) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(p)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(name)
		}
	}()
	// os.CreateTemp makes the file with mode 0600.
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, p); err != nil {
		return err
	}
	ok = true
	return nil
}

func save(p string, pp *Passport) error {
	raw, err := json.MarshalIndent(pp, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(p, append(raw, '\n'))
}

func load(p string) (*Passport, error) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var pp Passport
	if err := json.Unmarshal(raw, &pp); err != nil {
		return nil, fmt.Errorf("passport: read %s: %w", p, err)
	}
	if err := pp.validate(); err != nil {
		return nil, fmt.Errorf("passport: %s: %w", p, err)
	}
	return &pp, nil
}

func loadOrCreateLocked(dataDir string) (*Passport, string, error) {
	p, err := path(dataDir)
	if err != nil {
		return nil, "", err
	}
	pp, err := load(p)
	switch {
	case err == nil:
		return pp, p, nil
	case !errors.Is(err, os.ErrNotExist):
		// A passport that cannot be read is never replaced: a new one would
		// be another person to every server this device has joined.
		return nil, "", err
	}
	if pp, err = create(time.Now()); err != nil {
		return nil, "", err
	}
	if err := save(p, pp); err != nil {
		return nil, "", err
	}
	return pp, p, nil
}

// LoadOrCreate returns the passport of dataDir, creating it on first use with
// fresh keys. A new passport gets its DisplayName and PreferredHandle from
// the OS account and is not Onboarded: the user has not confirmed them.
func LoadOrCreate(dataDir string) (*Passport, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	pp, _, err := loadOrCreateLocked(dataDir)
	return pp, err
}

// NormalizeHandle lowercases a handle the user typed and strips a leading
// "@". It reports whether the result is a valid handle.
func NormalizeHandle(raw string) (string, bool) {
	h := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	return h, handleRE.MatchString(h)
}

// SaveProfile stores the name, handle and avatar color the user confirmed,
// and marks the passport Onboarded. An empty handle is derived from the
// display name; an empty color keeps the current one.
func SaveProfile(dataDir, displayName, handle, color string) (*Passport, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	pp, p, err := loadOrCreateLocked(dataDir)
	if err != nil {
		return nil, err
	}
	display := clip(displayName, maxDisplayRunes)
	if display == "" {
		return nil, errors.New("passport: a display name is required")
	}
	h := strings.TrimSpace(handle)
	if h == "" {
		h = DeriveHandle(display)
	} else {
		var ok bool
		if h, ok = NormalizeHandle(h); !ok {
			return nil, errors.New("passport: handle must be 2-24 characters of a-z, 0-9 and _")
		}
	}
	color = strings.TrimSpace(color)
	switch {
	case color == "":
		color = pp.AvatarColor
		if color == "" {
			color = defaultAvatar(pp.PersonID)
		}
	case !colorRE.MatchString(color):
		return nil, errors.New("passport: avatar color must look like #RRGGBB")
	}
	next := *pp
	next.DisplayName, next.PreferredHandle, next.AvatarColor, next.Onboarded = display, h, strings.ToUpper(color), true
	if err := save(p, &next); err != nil {
		return nil, err
	}
	return &next, nil
}

// BindDevice makes the passport's device the one a server already knows by
// deviceID (the ID in server_client.json), and names it. The device key is
// kept; the certificate is issued again for the new ID.
func BindDevice(dataDir, deviceID, deviceName string) (*Passport, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	pp, p, err := loadOrCreateLocked(dataDir)
	if err != nil {
		return nil, err
	}
	next := *pp
	if id := strings.TrimSpace(deviceID); id != "" {
		if len(id) < 3 || len(id) > 64 {
			return nil, errors.New("passport: device_id must be 3-64 characters")
		}
		next.DeviceID = id
	}
	if name := clip(deviceName, maxDisplayRunes); name != "" {
		next.DeviceName = name
	}
	if next.DeviceID == pp.DeviceID && next.DeviceName == pp.DeviceName {
		return pp, nil
	}
	if next.DeviceID != pp.DeviceID {
		rootPriv, err := unb64(next.UserRootPriv, ed25519.PrivateKeySize, "user root private key")
		if err != nil {
			return nil, err
		}
		devPub, err := unb64(next.DevicePub, ed25519.PublicKeySize, "device key")
		if err != nil {
			return nil, err
		}
		if next.DeviceCert, err = issueCert(ed25519.PrivateKey(rootPriv), next.PersonID, next.DeviceID, devPub, time.Now()); err != nil {
			return nil, err
		}
	}
	if err := save(p, &next); err != nil {
		return nil, err
	}
	return &next, nil
}

// ---------- Handles ----------

// isHan reports whether r is a CJK ideograph.
func isHan(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF)
}

// DeriveHandle turns a display name into a handle candidate of a-z, 0-9 and
// "_", at most 24 characters. Latin letters and digits are kept, Chinese
// characters become their pinyin ("张伟" gives "zhangwei"), and everything
// else separates words. A name that leaves fewer than two characters gives
// "user". For a name without Chinese characters the result is what the team
// server has always derived.
func DeriveHandle(display string) string {
	var sb strings.Builder
	lastUnderscore := true
	for _, r := range strings.ToLower(strings.TrimSpace(display)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			sb.WriteRune(r)
			lastUnderscore = false
		case isHan(r) && pinyinOf[r] != "":
			sb.WriteString(pinyinOf[r])
			lastUnderscore = false
		default:
			if !lastUnderscore {
				sb.WriteByte('_')
				lastUnderscore = true
			}
		}
	}
	h := strings.Trim(sb.String(), "_")
	if len(h) > 24 {
		h = strings.Trim(h[:24], "_")
	}
	if len(h) < 2 {
		return "user"
	}
	return h
}
