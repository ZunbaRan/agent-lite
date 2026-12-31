package serve

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"agentlite/internal/control"
	"agentlite/internal/passport"
)

const (
	roleAdmin  = "admin"
	roleMember = "member"

	statusActive   = "active"
	statusDisabled = "disabled"

	kindBootstrap = "bootstrap"
	kindUser      = "user"
	kindDevice    = "device"

	bootstrapTTL     = 24 * time.Hour
	defaultInviteTTL = 72 * time.Hour
	deviceInviteTTL  = 15 * time.Minute
	maxInviteTTL     = 90 * 24 * time.Hour
	maxInviteUses    = 1000

	// A token's last_used_at (and its device's last_seen_at) is written at
	// most this often.
	lastUsedGranularity = time.Minute
	// A user counts as online for this long after their last request.
	onlineWindow = 2 * time.Minute
)

var (
	handleRE   = regexp.MustCompile(`^[a-z0-9_]{2,24}$`)
	deviceIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{3,64}$`)
	inviteIDRE = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// identity is the authenticated caller of one request.
type identity struct {
	UID         string
	Handle      string
	DisplayName string
	Role        string
	DeviceID    string
}

func (id identity) admin() bool { return id.Role == roleAdmin }

// InviteRequest describes an invite to mint in process (the GUI and the CLI
// host use it; the HTTP routes build one after their role checks).
type InviteRequest struct {
	Kind        string        // "user" (default) | "device" | "bootstrap"
	Role        string        // server role of the new user: "member" (default) | "admin"
	UID         string        // kind "device": the user who gets another device
	ProjectID   string        // optional: also add the new user to this project
	ProjectRole string        // "owner" | "editor" (default) | "viewer"
	TTL         time.Duration // 0 = the default of the kind
	MaxUses     int           // 0 = 1
	CreatedBy   string        // uid, or "" for the server itself
}

// ---------- Secrets ----------

func hashSecret(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

// newToken returns an opaque bearer token: 32 random bytes, base64url.
func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// codeAlphabet has 32 symbols and leaves out I, O, 0 and 1, which are easy
// to misread.
const codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// newInviteCode returns "AL-XXXX-XXXX-XXXX": 60 random bits.
func newInviteCode() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, 0, 17)
	out = append(out, 'A', 'L')
	for i, c := range b {
		if i%4 == 0 {
			out = append(out, '-')
		}
		out = append(out, codeAlphabet[int(c)&31])
	}
	return string(out), nil
}

// canonicalCode is what gets hashed: upper case, letters and digits only, so
// a code typed in lower case or without its dashes still redeems.
func canonicalCode(raw string) string {
	var sb strings.Builder
	for _, r := range strings.ToUpper(raw) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func inviteIDOf(codeHash []byte) string {
	return hex.EncodeToString(codeHash)[:16]
}

// newUID returns "u-" followed by 10 lowercase base32 characters.
func newUID() (string, error) {
	b := make([]byte, 7)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	enc := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
	return "u-" + enc[:10], nil
}

func clip(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

// ---------- Handles ----------

// deriveHandle turns a display name into a handle candidate. It is the
// passport's rule, so a device and its servers derive the same handle; for a
// name in ASCII it gives what this server always gave.
func deriveHandle(display string) string { return passport.DeriveHandle(display) }

func handleExistsTx(tx *sql.Tx, handle string) (bool, error) {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM users WHERE handle = ?`, handle).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// freeHandleTx returns base, or base with the first number after it that
// makes it free ("leo", "leo2", "leo3").
func freeHandleTx(tx *sql.Tx, base string) (string, error) {
	handle := base
	for n := 2; ; n++ {
		taken, err := handleExistsTx(tx, handle)
		if err != nil {
			return "", err
		}
		if !taken {
			return handle, nil
		}
		suffix := fmt.Sprintf("%d", n)
		stem := base
		if len(stem)+len(suffix) > 24 {
			stem = stem[:24-len(suffix)]
		}
		handle = stem + suffix
	}
}

// createUserTx inserts a user. An explicit handle must be valid and free; a
// handle derived from the display name gets a numeric suffix when taken.
func createUserTx(tx *sql.Tx, displayName, handleReq, role string, now time.Time) (identity, error) {
	display := clip(displayName, 80)
	handle := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(handleReq), "@"))
	if handle != "" {
		if !handleRE.MatchString(handle) {
			return identity{}, control.ErrInvalidArg("handle must be 2-24 characters of a-z, 0-9 and _")
		}
		taken, err := handleExistsTx(tx, handle)
		if err != nil {
			return identity{}, err
		}
		if taken {
			return identity{}, control.ErrInvalidArg("handle @" + handle + " is already taken")
		}
	} else {
		var err error
		if handle, err = freeHandleTx(tx, deriveHandle(display)); err != nil {
			return identity{}, err
		}
	}
	if display == "" {
		display = handle
	}
	if role != roleAdmin {
		role = roleMember
	}
	uid, err := newUID()
	if err != nil {
		return identity{}, err
	}
	if _, err := tx.Exec(`INSERT INTO users (uid, handle, display_name, role, status, created_at) VALUES (?, ?, ?, ?, 'active', ?)`,
		uid, handle, display, role, now.Unix()); err != nil {
		return identity{}, err
	}
	return identity{UID: uid, Handle: handle, DisplayName: display, Role: role}, nil
}

// ---------- Devices and tokens ----------

// upsertDeviceTx registers a device for uid. A device that redeems again
// keeps its row and loses its earlier tokens.
func upsertDeviceTx(tx *sql.Tx, uid, deviceID, name, platform, appVersion string, now time.Time) (string, error) {
	id := strings.TrimSpace(deviceID)
	if id == "" {
		id = control.NewDeviceID()
	} else if !deviceIDRE.MatchString(id) {
		return "", control.ErrInvalidArg("device_id must be 3-64 characters of letters, digits, - and _")
	}
	name = clip(name, 80)
	if name == "" {
		name = "device"
	}
	platform = clip(strings.ToLower(platform), 16)
	if platform == "" {
		platform = "unknown"
	}
	appVersion = clip(appVersion, 32)

	var owner string
	err := tx.QueryRow(`SELECT uid FROM devices WHERE device_id = ?`, id).Scan(&owner)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.Exec(`INSERT INTO devices (device_id, uid, name, platform, app_version, created_at, last_seen_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, uid, name, platform, appVersion, now.Unix(), now.Unix()); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	case owner != uid:
		return "", control.ErrInvalidArg("this device is already registered to another user of this server")
	default:
		if _, err := tx.Exec(`UPDATE devices SET name = ?, platform = ?, app_version = ?, last_seen_at = ? WHERE device_id = ?`,
			name, platform, appVersion, now.Unix(), id); err != nil {
			return "", err
		}
		if _, err := tx.Exec(`UPDATE auth_tokens SET revoked_at = ? WHERE device_id = ? AND revoked_at IS NULL`, now.Unix(), id); err != nil {
			return "", err
		}
	}
	return id, nil
}

func issueTokenTx(tx *sql.Tx, uid, deviceID string, now time.Time) (string, error) {
	token, err := newToken()
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO auth_tokens (token_hash, uid, device_id, created_at, last_used_at) VALUES (?, ?, ?, ?, ?)`,
		hashSecret(token), uid, deviceID, now.Unix(), now.Unix()); err != nil {
		return "", err
	}
	return token, nil
}

// bearerToken extracts the token of an Authorization: Bearer header.
func bearerToken(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// authenticate resolves the caller. Revoked tokens and disabled users are
// rejected with 401 on the very next request.
func (s *Server) authenticate(r *http.Request) (identity, error) {
	token := bearerToken(r)
	if token == "" {
		return identity{}, control.ErrUnauthorized("missing bearer token")
	}
	hash := hashSecret(token)
	var id identity
	var status string
	var revoked sql.NullInt64
	var lastUsed int64
	err := s.db.QueryRow(`SELECT t.uid, t.device_id, t.revoked_at, t.last_used_at, u.handle, u.display_name, u.role, u.status
		FROM auth_tokens t JOIN users u ON u.uid = t.uid WHERE t.token_hash = ?`, hash).
		Scan(&id.UID, &id.DeviceID, &revoked, &lastUsed, &id.Handle, &id.DisplayName, &id.Role, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return identity{}, control.ErrUnauthorized("invalid token")
	}
	if err != nil {
		return identity{}, control.ErrInternal(err.Error())
	}
	if revoked.Valid {
		return identity{}, control.ErrUnauthorized("this device's token was revoked")
	}
	if status != statusActive {
		return identity{}, control.ErrUnauthorized("this account is disabled")
	}
	now := s.now()
	if now.Unix()-lastUsed >= int64(lastUsedGranularity/time.Second) {
		_, _ = s.db.Exec(`UPDATE auth_tokens SET last_used_at = ? WHERE token_hash = ?`, now.Unix(), hash)
		_, _ = s.db.Exec(`UPDATE devices SET last_seen_at = ? WHERE device_id = ?`, now.Unix(), id.DeviceID)
	}
	s.markSeen(id.UID, now)
	return id, nil
}

func (s *Server) markSeen(uid string, now time.Time) {
	s.mu.Lock()
	s.seen[uid] = now
	s.mu.Unlock()
}

func (s *Server) onlineSet() map[string]bool {
	now := s.now()
	out := map[string]bool{}
	s.mu.Lock()
	for uid, at := range s.seen {
		if now.Sub(at) <= onlineWindow {
			out[uid] = true
		} else {
			delete(s.seen, uid)
		}
	}
	s.mu.Unlock()
	return out
}

// ---------- Invites ----------

func (s *Server) joinCommand(code string) string {
	return "agent-lite server join " + s.PrimaryURL() + " --code " + code
}

// mintInviteTx stores the hash of a fresh code and returns the invite with
// the code in clear, the only time it is known.
func (s *Server) mintInviteTx(tx *sql.Tx, req InviteRequest, now time.Time) (control.ServerInvite, error) {
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = kindUser
	}
	if kind != kindBootstrap && kind != kindUser && kind != kindDevice {
		return control.ServerInvite{}, control.ErrInvalidArg("invite kind must be user, device or bootstrap")
	}
	role := strings.ToLower(strings.TrimSpace(req.Role))
	switch {
	case kind == kindBootstrap:
		role = roleAdmin
	case role == "":
		role = roleMember
	case role != roleAdmin && role != roleMember:
		return control.ServerInvite{}, control.ErrInvalidArg("role must be member or admin")
	}
	uid := strings.TrimSpace(req.UID)
	if kind == kindDevice {
		if uid == "" {
			return control.ServerInvite{}, control.ErrInvalidArg("a device invite needs a user")
		}
		var one int
		if err := tx.QueryRow(`SELECT 1 FROM users WHERE uid = ? AND status = 'active'`, uid).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return control.ServerInvite{}, control.ErrNotFound("user not found: " + uid)
			}
			return control.ServerInvite{}, err
		}
		role = roleMember // unused for a device invite: the user keeps their role
	} else {
		uid = ""
	}
	projectID := strings.TrimSpace(req.ProjectID)
	projectRole := strings.ToLower(strings.TrimSpace(req.ProjectRole))
	if projectID == "" || kind == kindDevice {
		projectID, projectRole = "", ""
	} else {
		if projectRole == "" {
			projectRole = "editor"
		}
		if projectRole != "owner" && projectRole != "editor" && projectRole != "viewer" {
			return control.ServerInvite{}, control.ErrInvalidArg("project_role must be owner, editor or viewer")
		}
		if !s.projectAllowed(projectID) {
			return control.ServerInvite{}, control.ErrForbidden("this host does not share that project")
		}
	}
	ttl := req.TTL
	if ttl <= 0 {
		switch kind {
		case kindBootstrap:
			ttl = bootstrapTTL
		case kindDevice:
			ttl = deviceInviteTTL
		default:
			ttl = defaultInviteTTL
		}
	}
	if ttl > maxInviteTTL {
		return control.ServerInvite{}, control.ErrInvalidArg("ttl cannot exceed 90 days")
	}
	maxUses := req.MaxUses
	if maxUses <= 0 {
		maxUses = 1
	}
	if maxUses > maxInviteUses || (kind != kindUser && maxUses != 1) {
		return control.ServerInvite{}, control.ErrInvalidArg("max_uses is out of range")
	}

	code, err := newInviteCode()
	if err != nil {
		return control.ServerInvite{}, err
	}
	hash := hashSecret(canonicalCode(code))
	expires := now.Add(ttl)
	if _, err := tx.Exec(`INSERT INTO invites (code_hash, kind, uid, server_role, project_id, project_role, created_by, created_at, expires_at, max_uses, uses)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		hash, kind, nullString(uid), role, nullString(projectID), nullString(projectRole), nullString(strings.TrimSpace(req.CreatedBy)),
		now.Unix(), expires.Unix(), maxUses); err != nil {
		return control.ServerInvite{}, err
	}
	actor := strings.TrimSpace(req.CreatedBy)
	if actor == "" {
		actor = "server"
	}
	if err := auditTx(tx, now, actor, "invite.create", inviteIDOf(hash), kind+" "+role); err != nil {
		return control.ServerInvite{}, err
	}
	return control.ServerInvite{
		ID:          inviteIDOf(hash),
		Code:        code,
		Kind:        kind,
		Role:        role,
		UID:         uid,
		ProjectID:   projectID,
		ProjectRole: projectRole,
		CreatedBy:   strings.TrimSpace(req.CreatedBy),
		CreatedAt:   unixTime(now.Unix()),
		ExpiresAt:   unixTime(expires.Unix()),
		MaxUses:     maxUses,
		JoinCommand: s.joinCommand(code),
		// The pin for whoever joins over https://. InviteURL and
		// CollabWebURL are composed by whoever shows the invite.
		TLSFingerprint: s.tlsFP,
	}, nil
}

func nullString(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

// CreateInvite mints an invite code. The code is returned once; the server
// keeps only its hash.
func (s *Server) CreateInvite(req InviteRequest) (control.ServerInvite, error) {
	var inv control.ServerInvite
	err := s.inTx(func(tx *sql.Tx) error {
		var err error
		inv, err = s.mintInviteTx(tx, req, s.now())
		return err
	})
	return inv, err
}

// ensureBootstrap mints the first-boot admin code while the server has no
// personal user account (excluding the built-in @admin console account).
// The code of an earlier start cannot be shown again (only its hash is stored),
// so each start without personal users replaces it.
func (s *Server) ensureBootstrap() error {
	var code string
	var expires time.Time
	err := s.inTx(func(tx *sql.Tx) error {
		var users int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE handle <> ?`, SuperAdminHandle).Scan(&users); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM invites WHERE kind = 'bootstrap'`); err != nil {
			return err
		}
		if users > 0 {
			return nil
		}
		inv, err := s.mintInviteTx(tx, InviteRequest{Kind: kindBootstrap}, s.now())
		if err != nil {
			return err
		}
		code, expires = inv.Code, inv.ExpiresAt
		return nil
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.bootstrapCode, s.bootstrapExpires = code, expires
	s.mu.Unlock()
	return nil
}

// BootstrapCode returns the single-use code that creates the first admin, or
// "" once it was redeemed, expired, or an admin exists.
func (s *Server) BootstrapCode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bootstrapCode == "" || !s.now().Before(s.bootstrapExpires) {
		return ""
	}
	return s.bootstrapCode
}

func (s *Server) clearBootstrap() {
	s.mu.Lock()
	s.bootstrapCode = ""
	s.mu.Unlock()
}

// redeemCaller is a redeem request that came with a token of this server:
// the device is signed in already.
type redeemCaller struct {
	id    identity
	token string
}

// memberRow is a user as redeeming needs it.
type memberRow struct {
	identity
	Status   string
	PersonID string
}

// memberByTx reads one user by a column this package names ("uid",
// "person_id" or "handle"; never input). found is false when there is none.
func memberByTx(tx *sql.Tx, column, value string) (m memberRow, found bool, err error) {
	err = tx.QueryRow(`SELECT uid, handle, display_name, role, status, person_id FROM users WHERE `+column+` = ?`, value).
		Scan(&m.UID, &m.Handle, &m.DisplayName, &m.Role, &m.Status, &m.PersonID)
	if errors.Is(err, sql.ErrNoRows) {
		return memberRow{}, false, nil
	}
	if err != nil {
		return memberRow{}, false, err
	}
	return m, true, nil
}

// redeemingMemberTx finds the account that already belongs to whoever
// redeems a user invite: the one of the token the request came with, or the
// one of the passport it proved. found is false for a newcomer.
//
// A person_id that is only claimed proves nothing. It is ignored for a
// newcomer and refused when that person has an account here: nobody gets
// into an account by naming it.
func redeemingMemberTx(tx *sql.Tx, via *redeemCaller, proof *passportProof, claimed string) (memberRow, bool, error) {
	switch {
	case via != nil:
		return memberByTx(tx, "uid", via.id.UID)
	case proof != nil:
		return memberByTx(tx, "person_id", proof.PersonID)
	case claimed != "":
		_, found, err := memberByTx(tx, "person_id", claimed)
		if err != nil {
			return memberRow{}, false, err
		}
		if found {
			return memberRow{}, false, control.ErrUnauthorized("this person already has an account on this server: sign the challenge of /v2/info with the passport, or send this device's token")
		}
	}
	return memberRow{}, false, nil
}

// bindPersonTx records that the account who is the passport person's. An
// account has one passport and a passport has one account.
func bindPersonTx(tx *sql.Tx, who *memberRow, personID string) error {
	if who.PersonID == personID {
		return nil
	}
	if who.PersonID != "" {
		return control.ErrForbidden("this account belongs to another passport")
	}
	owner, found, err := memberByTx(tx, "person_id", personID)
	if err != nil {
		return err
	}
	if found && owner.UID != who.UID {
		return control.ErrForbidden("this passport already has another account on this server")
	}
	if _, err := tx.Exec(`UPDATE users SET person_id = ? WHERE uid = ?`, personID, who.UID); err != nil {
		return err
	}
	who.PersonID = personID
	return nil
}

// checkDeviceKeyTx protects a device that registered a passport key:
// registering it again replaces its tokens, so only a request signed with
// that key may do it.
func checkDeviceKeyTx(tx *sql.Tx, deviceID string, proof *passportProof) error {
	if deviceID == "" {
		return nil
	}
	var pub string
	err := tx.QueryRow(`SELECT pubkey FROM devices WHERE device_id = ?`, deviceID).Scan(&pub)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if pub != "" && (proof == nil || proof.DevicePub != pub) {
		return control.ErrUnauthorized("this device is registered with a passport key: sign the challenge of /v2/info with it")
	}
	return nil
}

func projectRoleRank(role string) int {
	switch role {
	case "owner":
		return 3
	case "editor":
		return 2
	case "viewer":
		return 1
	}
	return 0
}

// joinProjectTx adds uid to the project of an invite. Someone who is a
// member already keeps their role unless the invite gives a higher one. A
// project that no longer exists is skipped.
func joinProjectTx(tx *sql.Tx, projectID, uid, role string, now time.Time) error {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM projects WHERE id = ?`, projectID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if role == "" {
		role = "editor"
	}
	var cur string
	err = tx.QueryRow(`SELECT role FROM project_members WHERE project_id = ? AND uid = ?`, projectID, uid).Scan(&cur)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = tx.Exec(`INSERT INTO project_members (project_id, uid, role, added_by, added_at) VALUES (?, ?, ?, ?, ?)`,
			projectID, uid, role, "invite", now.Unix())
	case err != nil:
	case projectRoleRank(role) > projectRoleRank(cur):
		_, err = tx.Exec(`UPDATE project_members SET role = ? WHERE project_id = ? AND uid = ?`, role, projectID, uid)
	}
	return err
}

// Redeem exchanges an invite code for a user (bootstrap, user) or for another
// device of an existing user (device), and returns that device's token.
//
// A user invite redeemed by someone who has an account here already (the
// invite to a second project) creates no second account: the request proves
// who sent it with the passport fields of the request (see
// verifyRedeemProof), and that account joins the invite's project. Over HTTP
// a token of this server proves it as well (POST /v2/auth/redeem).
func (s *Server) Redeem(req control.ServerRedeemRequest) (control.ServerRedeemResponse, error) {
	return s.redeem(req, nil, false)
}

// redeem is Redeem for a request that may have come with a token of this
// server (caller) and over TLS.
func (s *Server) redeem(req control.ServerRedeemRequest, caller *redeemCaller, overTLS bool) (control.ServerRedeemResponse, error) {
	canon := canonicalCode(req.Code)
	if canon == "" {
		return control.ServerRedeemResponse{}, control.ErrInvalidArg("code is required")
	}
	hash := hashSecret(canon)
	pwHash, err := s.invitePassword(hash, req.Password)
	if err != nil {
		return control.ServerRedeemResponse{}, err
	}
	proof, err := s.verifyRedeemProof(req, overTLS)
	if err != nil {
		return control.ServerRedeemResponse{}, err
	}
	claimed := strings.TrimSpace(req.PersonID)
	now := s.now()
	var out control.ServerRedeemResponse
	usedBootstrap := false
	err = s.inTx(func(tx *sql.Tx) error {
		var kind, serverRole string
		var invUID, projectID, projectRole sql.NullString
		var expires int64
		var maxUses, uses int
		err := tx.QueryRow(`SELECT kind, uid, server_role, project_id, project_role, expires_at, max_uses, uses FROM invites WHERE code_hash = ?`, hash).
			Scan(&kind, &invUID, &serverRole, &projectID, &projectRole, &expires, &maxUses, &uses)
		if errors.Is(err, sql.ErrNoRows) {
			return control.ErrNotFound("invite code not recognised")
		}
		if err != nil {
			return err
		}
		if expires <= now.Unix() || uses >= maxUses {
			return control.ErrGone("invite code expired or already used")
		}

		var who memberRow
		existing := false // the account was there before this request
		via := caller
		switch kind {
		case kindDevice:
			// The invite names the account; the token of another device
			// plays no part.
			via = nil
			m, found, err := memberByTx(tx, "uid", invUID.String)
			if err != nil {
				return err
			}
			if !found {
				return control.ErrGone("the user of this invite no longer exists")
			}
			who, existing = m, true
		default:
			if kind == kindBootstrap {
				var users int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE handle <> ?`, SuperAdminHandle).Scan(&users); err != nil {
					return err
				}
				if users > 0 {
					return control.ErrGone("this server already has an admin")
				}
				serverRole = roleAdmin
			}
			m, found, err := redeemingMemberTx(tx, via, proof, claimed)
			if err != nil {
				return err
			}
			if found {
				who, existing = m, true
			} else {
				via = nil
				id, err := createUserTx(tx, req.DisplayName, req.Handle, serverRole, now)
				if err != nil {
					return err
				}
				who = memberRow{identity: id, Status: statusActive}
			}
		}
		if who.Status != statusActive {
			return control.ErrForbidden("this account is disabled")
		}
		if proof != nil {
			if err := bindPersonTx(tx, &who, proof.PersonID); err != nil {
				return err
			}
		}
		if err := setInvitePasswordTx(tx, who.UID, pwHash); err != nil {
			return err
		}

		var deviceID, token string
		if via != nil {
			// Signed in on this device already: it keeps its token.
			deviceID, token = via.id.DeviceID, via.token
			if proof != nil && proof.DeviceID == deviceID {
				if _, err := tx.Exec(`UPDATE devices SET pubkey = ? WHERE device_id = ? AND uid = ? AND pubkey = ''`, proof.DevicePub, deviceID, who.UID); err != nil {
					return err
				}
			}
		} else {
			wantID := strings.TrimSpace(req.DeviceID)
			if wantID == "" && proof != nil {
				wantID = proof.DeviceID
			}
			if err := checkDeviceKeyTx(tx, wantID, proof); err != nil {
				return err
			}
			var err error
			if deviceID, err = upsertDeviceTx(tx, who.UID, wantID, req.DeviceName, req.Platform, req.AppVersion, now); err != nil {
				return err
			}
			if proof != nil && proof.DeviceID == deviceID {
				if _, err := tx.Exec(`UPDATE devices SET pubkey = ? WHERE device_id = ?`, proof.DevicePub, deviceID); err != nil {
					return err
				}
			}
			if token, err = issueTokenTx(tx, who.UID, deviceID, now); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE invites SET uses = uses + 1 WHERE code_hash = ?`, hash); err != nil {
			return err
		}
		// An invite may also add its user to a Team Project.
		if kind != kindDevice && projectID.Valid && projectID.String != "" {
			if !s.projectAllowed(projectID.String) {
				return control.ErrForbidden("this host no longer shares the project of this invite")
			}
			if err := joinProjectTx(tx, projectID.String, who.UID, projectRole.String, now); err != nil {
				return err
			}
		}
		detail := kind + " device=" + deviceID
		if existing && kind != kindDevice {
			detail += " member"
		}
		if err := auditTx(tx, now, who.UID, "invite.redeem", inviteIDOf(hash), detail); err != nil {
			return err
		}
		usedBootstrap = kind == kindBootstrap
		out = control.ServerRedeemResponse{
			UID:            who.UID,
			PersonID:       who.PersonID,
			Handle:         who.Handle,
			DisplayName:    who.DisplayName,
			Role:           who.Role,
			DeviceID:       deviceID,
			Token:          token,
			ServerID:       s.meta.ServerID,
			ServerName:     s.meta.Name,
			TLSFingerprint: s.tlsFP,
		}
		return nil
	})
	if err != nil {
		return control.ServerRedeemResponse{}, err
	}
	if usedBootstrap {
		s.clearBootstrap()
	}
	s.markSeen(out.UID, now)
	return out, nil
}

// LocalAdmin describes the machine that hosts the server, for
// EnsureLocalAdmin. PersonID and DevicePubKey come from its passport; they
// are taken on trust, as is everything a caller in this process says.
type LocalAdmin struct {
	DisplayName  string
	Handle       string
	DeviceID     string
	DeviceName   string
	AppVersion   string
	PersonID     string
	DevicePubKey string
}

// SetLocalIdentity tells the server the passport of the machine that hosts
// it, for EnsureLocalAdminDevice, whose signature has no room for it.
func (s *Server) SetLocalIdentity(personID, devicePubKey string) {
	s.mu.Lock()
	s.localPersonID, s.localDevicePub = strings.TrimSpace(personID), strings.TrimSpace(devicePubKey)
	s.mu.Unlock()
}

// EnsureLocalAdminDevice is EnsureLocalAdmin with the passport given to
// SetLocalIdentity, if any.
func (s *Server) EnsureLocalAdminDevice(displayName, handle, deviceID, deviceName, appVersion string) (control.ServerRedeemResponse, error) {
	s.mu.Lock()
	personID, devicePub := s.localPersonID, s.localDevicePub
	s.mu.Unlock()
	return s.EnsureLocalAdmin(LocalAdmin{
		DisplayName: displayName, Handle: handle,
		DeviceID: deviceID, DeviceName: deviceName, AppVersion: appVersion,
		PersonID: personID, DevicePubKey: devicePub,
	})
}

// EnsureLocalAdmin registers the machine that hosts this server as an admin
// device, with no invite code: whoever can call it already owns the server's
// data directory. It is what lets a desktop app that hosts the server join
// it in one click.
//
// The account is the one of the device (the same user comes back with a
// fresh token), else the one of the passport person, else an admin with the
// requested handle. Otherwise a new admin is created. A handle is a name and
// proves nothing: a member who happens to have the requested handle is left
// alone, and the new admin gets the handle with a number after it. The user
// ends up an active admin in every case, and any pending bootstrap code is
// withdrawn.
func (s *Server) EnsureLocalAdmin(in LocalAdmin) (control.ServerRedeemResponse, error) {
	now := s.now()
	personID := strings.TrimSpace(in.PersonID)
	if !passport.ValidPersonID(personID) {
		personID = ""
	}
	devicePub := strings.TrimSpace(in.DevicePubKey)
	if raw, err := base64.StdEncoding.DecodeString(devicePub); err != nil || len(raw) != 32 {
		devicePub = ""
	}
	var out control.ServerRedeemResponse
	err := s.inTx(func(tx *sql.Tx) error {
		var who memberRow
		found := false
		if id := strings.TrimSpace(in.DeviceID); id != "" {
			var uid string
			err := tx.QueryRow(`SELECT uid FROM devices WHERE device_id = ?`, id).Scan(&uid)
			switch {
			case err == nil:
				if who, found, err = memberByTx(tx, "uid", uid); err != nil {
					return err
				}
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}
		if !found && personID != "" {
			var err error
			if who, found, err = memberByTx(tx, "person_id", personID); err != nil {
				return err
			}
		}
		handle := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(in.Handle), "@"))
		if !found && handle != "" {
			m, ok, err := memberByTx(tx, "handle", handle)
			if err != nil {
				return err
			}
			if ok && m.Role == roleAdmin && (m.PersonID == "" || personID == "" || m.PersonID == personID) {
				who, found = m, true
			}
		}
		if found {
			if _, err := tx.Exec(`UPDATE users SET role = 'admin', status = 'active' WHERE uid = ?`, who.UID); err != nil {
				return err
			}
			who.Role = roleAdmin
		} else {
			if handleRE.MatchString(handle) {
				var err error
				if handle, err = freeHandleTx(tx, handle); err != nil {
					return err
				}
			}
			id, err := createUserTx(tx, in.DisplayName, handle, roleAdmin, now)
			if err != nil {
				return err
			}
			who = memberRow{identity: id, Status: statusActive}
		}
		if personID != "" && who.PersonID == "" {
			res, err := tx.Exec(`UPDATE users SET person_id = ? WHERE uid = ? AND NOT EXISTS (SELECT 1 FROM users WHERE person_id = ?)`,
				personID, who.UID, personID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				who.PersonID = personID
			}
		}
		id, err := upsertDeviceTx(tx, who.UID, in.DeviceID, in.DeviceName, runtime.GOOS, in.AppVersion, now)
		if err != nil {
			return err
		}
		if devicePub != "" {
			if _, err := tx.Exec(`UPDATE devices SET pubkey = ? WHERE device_id = ?`, devicePub, id); err != nil {
				return err
			}
		}
		token, err := issueTokenTx(tx, who.UID, id, now)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM invites WHERE kind = 'bootstrap'`); err != nil {
			return err
		}
		if err := auditTx(tx, now, who.UID, "admin.local_join", id, ""); err != nil {
			return err
		}
		out = control.ServerRedeemResponse{
			UID:            who.UID,
			PersonID:       who.PersonID,
			Handle:         who.Handle,
			DisplayName:    who.DisplayName,
			Role:           who.Role,
			DeviceID:       id,
			Token:          token,
			ServerID:       s.meta.ServerID,
			ServerName:     s.meta.Name,
			TLSFingerprint: s.tlsFP,
		}
		return nil
	})
	if err != nil {
		return control.ServerRedeemResponse{}, err
	}
	s.clearBootstrap()
	s.markSeen(out.UID, now)
	return out, nil
}

// ListInvites returns the stored invites, newest first, without their codes.
func (s *Server) ListInvites() ([]control.ServerInvite, error) {
	rows, err := s.db.Query(`SELECT code_hash, kind, uid, server_role, project_id, project_role, created_by, created_at, expires_at, max_uses, uses
		FROM invites ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []control.ServerInvite{}
	for rows.Next() {
		var hash []byte
		var inv control.ServerInvite
		var uid, projectID, projectRole, createdBy sql.NullString
		var created, expires int64
		if err := rows.Scan(&hash, &inv.Kind, &uid, &inv.Role, &projectID, &projectRole, &createdBy, &created, &expires, &inv.MaxUses, &inv.Uses); err != nil {
			return nil, err
		}
		inv.ID = inviteIDOf(hash)
		inv.UID, inv.ProjectID, inv.ProjectRole, inv.CreatedBy = uid.String, projectID.String, projectRole.String, createdBy.String
		inv.CreatedAt, inv.ExpiresAt = unixTime(created), unixTime(expires)
		out = append(out, inv)
	}
	return out, rows.Err()
}

// DeleteInvite withdraws an invite by the ID ListInvites shows.
func (s *Server) DeleteInvite(id, actorUID string) error {
	id = strings.ToLower(strings.TrimSpace(id))
	if !inviteIDRE.MatchString(id) {
		return control.ErrInvalidArg("invalid invite id")
	}
	return s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM invites WHERE lower(substr(hex(code_hash), 1, 16)) = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return control.ErrNotFound("invite not found: " + id)
		}
		if actorUID == "" {
			actorUID = "server"
		}
		return auditTx(tx, s.now(), actorUID, "invite.delete", id, "")
	})
}

// ---------- Users and devices ----------

// ListUsers returns the user directory, oldest first.
func (s *Server) ListUsers() ([]control.ServerUser, error) {
	online := s.onlineSet()
	rows, err := s.db.Query(`SELECT uid, handle, display_name, role, status, created_at, password_hash <> '' FROM users ORDER BY created_at, uid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []control.ServerUser{}
	for rows.Next() {
		var u control.ServerUser
		var created int64
		if err := rows.Scan(&u.UID, &u.Handle, &u.DisplayName, &u.Role, &u.Status, &created, &u.HasPassword); err != nil {
			return nil, err
		}
		u.CreatedAt = unixTime(created)
		u.Online = online[u.UID] && u.Status == statusActive
		out = append(out, u)
	}
	return out, rows.Err()
}

// ListDevices returns every device of the server, oldest first.
func (s *Server) ListDevices() ([]control.ServerDevice, error) {
	return s.listDevices("")
}

// listDevices returns the devices of one user, or of everyone when uid is "".
func (s *Server) listDevices(uid string) ([]control.ServerDevice, error) {
	q := `SELECT d.device_id, d.uid, u.handle, d.name, d.platform, d.app_version, d.created_at, d.last_seen_at,
		(SELECT COUNT(*) FROM auth_tokens t WHERE t.device_id = d.device_id AND t.revoked_at IS NULL)
		FROM devices d JOIN users u ON u.uid = d.uid`
	var args []any
	if uid != "" {
		q += ` WHERE d.uid = ?`
		args = append(args, uid)
	}
	q += ` ORDER BY d.created_at, d.device_id`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []control.ServerDevice{}
	for rows.Next() {
		var d control.ServerDevice
		var created, seen int64
		var live int
		if err := rows.Scan(&d.DeviceID, &d.UID, &d.Handle, &d.Name, &d.Platform, &d.AppVersion, &created, &seen, &live); err != nil {
			return nil, err
		}
		d.CreatedAt, d.LastSeenAt = unixTime(created), unixTime(seen)
		d.Revoked = live == 0
		out = append(out, d)
	}
	return out, rows.Err()
}

// RevokeDevice revokes every token of a device. Its next request gets 401.
func (s *Server) RevokeDevice(deviceID string) error {
	return s.revokeDevice(nil, deviceID)
}

// revokeDevice checks that actor (nil for the server itself) owns the device
// or is an admin, then revokes its tokens.
func (s *Server) revokeDevice(actor *identity, deviceID string) error {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return control.ErrInvalidArg("device id is required")
	}
	err := s.inTx(func(tx *sql.Tx) error {
		var owner string
		err := tx.QueryRow(`SELECT uid FROM devices WHERE device_id = ?`, deviceID).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return control.ErrNotFound("device not found: " + deviceID)
		}
		if err != nil {
			return err
		}
		actorUID := "server"
		if actor != nil {
			if !actor.admin() && actor.UID != owner {
				return control.ErrForbidden("only an admin can revoke another user's device")
			}
			actorUID = actor.UID
		}
		now := s.now()
		if _, err := tx.Exec(`UPDATE auth_tokens SET revoked_at = ? WHERE device_id = ? AND revoked_at IS NULL`, now.Unix(), deviceID); err != nil {
			return err
		}
		return auditTx(tx, now, actorUID, "device.revoke", deviceID, "")
	})
	if err != nil {
		return err
	}
	// Its connection would go on carrying the user's threads and tool calls.
	s.hub.drop("", deviceID)
	return nil
}

// patchUser changes a display name (self or admin) and, for admins, a role
// or a status. The server always keeps one active admin.
func (s *Server) patchUser(actor identity, uid string, patch control.ServerUserPatch) (control.ServerUser, error) {
	uid, err := s.resolveUID(uid, actor.UID)
	if err != nil {
		return control.ServerUser{}, err
	}
	if !actor.admin() && actor.UID != uid {
		return control.ServerUser{}, control.ErrForbidden("only an admin can change another user")
	}
	if (patch.Role != nil || patch.Status != nil) && !actor.admin() {
		return control.ServerUser{}, control.ErrForbidden("only an admin can change a role or a status")
	}
	var out control.ServerUser
	disabled := false
	err = s.inTx(func(tx *sql.Tx) error {
		var created int64
		err := tx.QueryRow(`SELECT uid, handle, display_name, role, status, created_at, password_hash <> '' FROM users WHERE uid = ?`, uid).
			Scan(&out.UID, &out.Handle, &out.DisplayName, &out.Role, &out.Status, &created, &out.HasPassword)
		if errors.Is(err, sql.ErrNoRows) {
			return control.ErrNotFound("user not found: " + uid)
		}
		if err != nil {
			return err
		}
		out.CreatedAt = unixTime(created)
		wasActiveAdmin := out.Role == roleAdmin && out.Status == statusActive

		if patch.DisplayName != nil {
			name := clip(*patch.DisplayName, 80)
			if name == "" {
				return control.ErrInvalidArg("display_name cannot be empty")
			}
			out.DisplayName = name
		}
		if patch.Role != nil {
			role := strings.ToLower(strings.TrimSpace(*patch.Role))
			if role != roleAdmin && role != roleMember {
				return control.ErrInvalidArg("role must be member or admin")
			}
			out.Role = role
		}
		if patch.Status != nil {
			st := strings.ToLower(strings.TrimSpace(*patch.Status))
			if st != statusActive && st != statusDisabled {
				return control.ErrInvalidArg("status must be active or disabled")
			}
			out.Status = st
		}
		if out.Handle == SuperAdminHandle && out.Role != roleAdmin {
			return control.ErrInvalidArg("the built-in @admin account must remain an admin")
		}
		if wasActiveAdmin && !(out.Role == roleAdmin && out.Status == statusActive) {
			var admins, personalAdmins int
			if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN handle <> ? THEN 1 ELSE 0 END), 0) FROM users WHERE role = 'admin' AND status = 'active'`, SuperAdminHandle).
				Scan(&admins, &personalAdmins); err != nil {
				return err
			}
			if admins <= 1 || (out.Handle != SuperAdminHandle && personalAdmins <= 1) {
				return control.ErrInvalidArg("the server must keep at least one active admin")
			}
		}
		if _, err := tx.Exec(`UPDATE users SET display_name = ?, role = ?, status = ? WHERE uid = ?`,
			out.DisplayName, out.Role, out.Status, uid); err != nil {
			return err
		}
		disabled = out.Status == statusDisabled
		return auditTx(tx, s.now(), actor.UID, "user.update", uid, out.Role+" "+out.Status)
	})
	if err != nil {
		return control.ServerUser{}, err
	}
	if disabled {
		// A disabled user's tokens are rejected from now on; stop their tenant.
		s.hub.drop(uid, "")
		s.threads.StopUser(uid)
		s.tenants.unload(uid, true)
	} else {
		out.Online = s.onlineSet()[uid]
	}
	return out, nil
}

// isProjectOwner reports whether uid owns the Team Project.
func (s *Server) isProjectOwner(uid, projectID string) bool {
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM project_members WHERE project_id = ? AND uid = ? AND role = 'owner'`, projectID, uid).Scan(&one)
	return err == nil
}

// ---------- Throttling of codes and passwords ----------

const (
	redeemFailureWindow = time.Minute
	redeemFailureLimit  = 10
)

// redeemAllowed reports whether key (a client address) may try a code. Ten
// wrong codes in a minute lock that address out until the window passes.
func (s *Server) redeemAllowed(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.recentFailuresLocked(key)) < redeemFailureLimit
}

func (s *Server) noteRedeemFailure(key string) {
	s.mu.Lock()
	s.noteFailureLocked(key)
	s.mu.Unlock()
}

func (s *Server) recentFailuresLocked(key string) []time.Time {
	kept := pruneFailures(s.redeemFails[key], s.now())
	if len(kept) == 0 {
		delete(s.redeemFails, key)
	} else {
		s.redeemFails[key] = kept
	}
	return kept
}

func (s *Server) noteFailureLocked(key string) {
	if len(s.redeemFails) > 4096 { // bound the table under a flood of addresses
		s.redeemFails = map[string][]time.Time{}
	}
	s.redeemFails[key] = append(s.redeemFails[key], s.now())
}
