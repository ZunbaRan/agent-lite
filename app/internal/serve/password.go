package serve

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/scrypt"

	"agentlite/internal/control"
)

// Accounts with a password: sign-in from any device with @handle and
// password, and the administration of accounts.
//
// A password is never logged or audited, and only its scrypt hash is stored.
// Hashing takes 32 MiB and some 100 ms, so it runs outside of database
// transactions and at most two at a time.

const (
	scryptLogN = 15
	scryptR    = 8
	scryptP    = 1

	minPasswordRunes = 1
	maxPasswordBytes = 256

	// Attempts on one account from all addresses together, per
	// redeemFailureWindow. It is higher than the limit per address so that a
	// single machine cannot keep somebody else out.
	accountAttemptLimit = 30

	// How long the code of an account created without a password is valid.
	accountInviteTTL = defaultInviteTTL
)

var hashSlots = make(chan struct{}, 2)

func derivePassword(pw string, salt []byte, logN, r, p, keyLen int) ([]byte, error) {
	hashSlots <- struct{}{}
	defer func() { <-hashSlots }()
	return scrypt.Key([]byte(pw), salt, 1<<logN, r, p, keyLen)
}

func checkPassword(pw string) error {
	if utf8.RuneCountInString(pw) < minPasswordRunes {
		return control.ErrInvalidArg("a password cannot be empty")
	}
	if len(pw) > maxPasswordBytes {
		return control.ErrInvalidArg(fmt.Sprintf("a password can be at most %d bytes long", maxPasswordBytes))
	}
	return nil
}

// hashPassword returns "scrypt$<log2 N>$<r>$<p>$<salt>$<key>".
func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := derivePassword(pw, salt, scryptLogN, scryptR, scryptP, 32)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("scrypt$%d$%d$%d$%s$%s", scryptLogN, scryptR, scryptP, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// verifyPassword compares pw with a stored hash. An account without a
// password, or no account at all (stored == ""), costs the same time as a
// wrong password, so that the answer does not tell them apart.
func verifyPassword(pw, stored string) bool {
	if len(pw) > maxPasswordBytes {
		return false
	}
	parts := strings.Split(stored, "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		_, _ = derivePassword(pw, make([]byte, 16), scryptLogN, scryptR, scryptP, 32)
		return false
	}
	logN, err1 := strconv.Atoi(parts[1])
	r, err2 := strconv.Atoi(parts[2])
	p, err3 := strconv.Atoi(parts[3])
	salt, err4 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err5 := base64.RawStdEncoding.DecodeString(parts[5])
	if errors.Join(err1, err2, err3, err4, err5) != nil || logN < 1 || logN > 20 || len(want) < 16 {
		return false
	}
	got, err := derivePassword(pw, salt, logN, r, p, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// ---------- Throttling ----------

func tooManyAttempts() *control.APIError {
	return &control.APIError{Status: http.StatusTooManyRequests, Code: control.CodeBusy, Message: "too many failed attempts; wait a minute and try again"}
}

// takeAttempt counts an attempt on key before it is made, so that many
// requests at once cannot all slip under the limit. giveBack forgets it: call
// it when the attempt turned out to be right.
func (s *Server) takeAttempt(key string, limit int) (giveBack func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.recentFailuresLocked(key)) >= limit {
		return nil, false
	}
	s.noteFailureLocked(key)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if n := len(s.redeemFails[key]); n > 0 {
			s.redeemFails[key] = s.redeemFails[key][:n-1]
		}
	}, true
}

// ---------- Sign-in ----------

func normalizeHandle(raw string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
}

// login signs a device in to an existing account. addr is the client's
// address. A wrong handle, a wrong password and an account without a password
// all get the same answer.
func (s *Server) login(req control.ServerLoginRequest, addr string) (control.ServerRedeemResponse, error) {
	handle := normalizeHandle(req.Handle)
	if handle == "" || req.Password == "" {
		return control.ServerRedeemResponse{}, control.ErrInvalidArg("handle and password are required")
	}
	addrBack, ok := s.takeAttempt(addr, redeemFailureLimit)
	if !ok {
		return control.ServerRedeemResponse{}, tooManyAttempts()
	}
	wrong := control.ErrUnauthorized("wrong handle or password")
	if !handleRE.MatchString(handle) {
		verifyPassword(req.Password, "")
		return control.ServerRedeemResponse{}, wrong
	}
	acctBack, ok := s.takeAttempt("login:"+handle, accountAttemptLimit)
	if !ok {
		return control.ServerRedeemResponse{}, tooManyAttempts()
	}
	var stored string
	err := s.db.QueryRow(`SELECT password_hash FROM users WHERE handle = ?`, handle).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return control.ServerRedeemResponse{}, err
	}
	if !verifyPassword(req.Password, stored) {
		return control.ServerRedeemResponse{}, wrong
	}
	addrBack()
	acctBack()

	now := s.now()
	var out control.ServerRedeemResponse
	err = s.inTx(func(tx *sql.Tx) error {
		var who identity
		var status string
		// The hash is compared again: the password may have been reset while
		// it was being checked.
		err := tx.QueryRow(`SELECT uid, handle, display_name, role, status FROM users WHERE handle = ? AND password_hash = ?`, handle, stored).
			Scan(&who.UID, &who.Handle, &who.DisplayName, &who.Role, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return wrong
		}
		if err != nil {
			return err
		}
		if status != statusActive {
			return control.ErrForbidden("this account is disabled")
		}
		deviceID, err := upsertDeviceTx(tx, who.UID, req.DeviceID, req.DeviceName, req.Platform, req.AppVersion, now)
		if err != nil {
			return err
		}
		token, err := issueTokenTx(tx, who.UID, deviceID, now)
		if err != nil {
			return err
		}
		if err := auditTx(tx, now, who.UID, "user.login", who.UID, "device="+deviceID); err != nil {
			return err
		}
		out = control.ServerRedeemResponse{
			UID:         who.UID,
			Handle:      who.Handle,
			DisplayName: who.DisplayName,
			Role:        who.Role,
			DeviceID:    deviceID,
			Token:       token,
			ServerID:    s.meta.ServerID,
			ServerName:  s.meta.Name,
		}
		return nil
	})
	if err != nil {
		return control.ServerRedeemResponse{}, err
	}
	s.markSeen(out.UID, now)
	return out, nil
}

// ---------- Accounts ----------

// resolveUID turns "me" (self), an @handle or a uid into a uid.
func (s *Server) resolveUID(ref, self string) (string, error) {
	ref = strings.TrimSpace(ref)
	switch {
	case ref == "me" && self != "":
		return self, nil
	case strings.HasPrefix(ref, "@"):
		var uid string
		err := s.db.QueryRow(`SELECT uid FROM users WHERE handle = ?`, normalizeHandle(ref)).Scan(&uid)
		if errors.Is(err, sql.ErrNoRows) {
			return "", control.ErrNotFound("user not found: " + ref)
		}
		return uid, err
	}
	return ref, nil
}

func (s *Server) userByUID(uid string) (u control.ServerUser, passwordHash string, err error) {
	var created int64
	err = s.db.QueryRow(`SELECT uid, handle, display_name, role, status, created_at, password_hash FROM users WHERE uid = ?`, uid).
		Scan(&u.UID, &u.Handle, &u.DisplayName, &u.Role, &u.Status, &created, &passwordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return u, "", control.ErrNotFound("user not found: " + uid)
	}
	u.CreatedAt = unixTime(created)
	u.HasPassword = passwordHash != ""
	return u, passwordHash, err
}

// SetPassword sets a user's password on behalf of the server's host. The
// user's other devices are signed out; keepDevice, when set, is not.
func (s *Server) SetPassword(user, password, keepDevice string) (control.ServerUser, error) {
	return s.setPassword(nil, control.ServerPasswordRequest{User: user, New: password}, keepDevice)
}

// setPassword changes the caller's own password, which leaves their devices
// signed in, or resets another user's, which signs that user out everywhere.
// actor is nil for the server's host.
func (s *Server) setPassword(actor *identity, req control.ServerPasswordRequest, keepDevice string) (control.ServerUser, error) {
	ref, self := req.User, ""
	if actor != nil {
		self = actor.UID
		if strings.TrimSpace(ref) == "" {
			ref = "me"
		}
	}
	uid, err := s.resolveUID(ref, self)
	if err != nil {
		return control.ServerUser{}, err
	}
	own := actor != nil && uid == actor.UID
	if actor != nil && !own && !actor.admin() {
		return control.ServerUser{}, control.ErrForbidden("only an admin can reset another user's password")
	}
	if err := checkPassword(req.New); err != nil {
		return control.ServerUser{}, err
	}
	u, stored, err := s.userByUID(uid)
	if err != nil {
		return control.ServerUser{}, err
	}
	initialSuperAdmin := own && u.Handle == SuperAdminHandle && s.hasInitialAdminPasswordFile()
	if own && stored != "" && !(initialSuperAdmin && req.Current == "") {
		giveBack, ok := s.takeAttempt("password:"+uid, redeemFailureLimit)
		if !ok {
			return control.ServerUser{}, tooManyAttempts()
		}
		if !verifyPassword(req.Current, stored) {
			return control.ServerUser{}, control.ErrForbidden("the current password is wrong")
		}
		giveBack()
	}
	hash, err := hashPassword(req.New)
	if err != nil {
		return control.ServerUser{}, err
	}
	by, action := "server", "user.password_reset"
	if actor != nil {
		by = actor.UID
	}
	if own {
		action = "user.password_change"
	}
	err = s.inTx(func(tx *sql.Tx) error {
		now := s.now()
		res, err := tx.Exec(`UPDATE users SET password_hash = ? WHERE uid = ? AND password_hash = ?`, hash, uid, stored)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return control.ErrBusy("the password was changed at the same time; try again")
		}
		if !own {
			if _, err := tx.Exec(`UPDATE auth_tokens SET revoked_at = ? WHERE uid = ? AND revoked_at IS NULL AND device_id <> ?`, now.Unix(), uid, keepDevice); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM invites WHERE kind = 'device' AND uid = ?`, uid); err != nil {
				return err
			}
		}
		return auditTx(tx, now, by, action, uid, "")
	})
	if err != nil {
		return control.ServerUser{}, err
	}
	if !own {
		s.hub.drop(uid, "") // a device that keeps its token connects again
	}
	if u.Handle == SuperAdminHandle {
		s.removeInitialAdminPasswordFile()
	}
	u.HasPassword = true
	u.Online = s.onlineSet()[uid] && u.Status == statusActive
	return u, nil
}

// CreateUser creates an account on behalf of the server's host.
func (s *Server) CreateUser(req control.ServerUserCreateRequest) (control.ServerUserCreateResponse, error) {
	return s.createUser("", req)
}

// createUser creates an account. Without a password the answer carries a
// single-use code for the user's first device. createdBy is "" for the host.
func (s *Server) createUser(createdBy string, req control.ServerUserCreateRequest) (control.ServerUserCreateResponse, error) {
	var out control.ServerUserCreateResponse
	if normalizeHandle(req.Handle) == "" {
		return out, control.ErrInvalidArg("handle is required")
	}
	role := strings.ToLower(strings.TrimSpace(req.Role))
	if role == "" {
		role = roleMember
	}
	if role != roleAdmin && role != roleMember {
		return out, control.ErrInvalidArg("role must be member or admin")
	}
	hash := ""
	if req.Password != "" {
		if err := checkPassword(req.Password); err != nil {
			return out, err
		}
		var err error
		if hash, err = hashPassword(req.Password); err != nil {
			return out, err
		}
	}
	first := false
	err := s.inTx(func(tx *sql.Tx) error {
		now := s.now()
		var users int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM users WHERE handle <> ?`, SuperAdminHandle).Scan(&users); err != nil {
			return err
		}
		if first = users == 0 && normalizeHandle(req.Handle) != SuperAdminHandle; first {
			// The bootstrap code works only while there is nobody, so a first
			// member would leave the server without a way to get an admin.
			if role != roleAdmin {
				return control.ErrInvalidArg("the first account of a server must be an admin")
			}
			if _, err := tx.Exec(`DELETE FROM invites WHERE kind = 'bootstrap'`); err != nil {
				return err
			}
		}
		who, err := createUserTx(tx, req.DisplayName, req.Handle, role, now)
		if err != nil {
			return err
		}
		if hash != "" {
			if _, err := tx.Exec(`UPDATE users SET password_hash = ? WHERE uid = ?`, hash, who.UID); err != nil {
				return err
			}
		} else {
			inv, err := s.mintInviteTx(tx, InviteRequest{Kind: kindDevice, UID: who.UID, TTL: accountInviteTTL, CreatedBy: createdBy}, now)
			if err != nil {
				return err
			}
			out.Invite = &inv
		}
		out.User = control.ServerUser{
			UID: who.UID, Handle: who.Handle, DisplayName: who.DisplayName, Role: who.Role,
			Status: statusActive, CreatedAt: unixTime(now.Unix()), HasPassword: hash != "",
		}
		by := createdBy
		if by == "" {
			by = "server"
		}
		return auditTx(tx, now, by, "user.create", who.UID, who.Role)
	})
	if err != nil {
		return control.ServerUserCreateResponse{}, err
	}
	if first {
		s.clearBootstrap()
	}
	return out, nil
}

// UpdateUser changes a user's name, role or status on behalf of the host.
func (s *Server) UpdateUser(user string, patch control.ServerUserPatch) (control.ServerUser, error) {
	return s.patchUser(identity{UID: "server", Role: roleAdmin}, user, patch)
}

// invitePassword hashes the password that comes with an invite code. A code
// that does not exist is refused first: it must not cost a hash.
func (s *Server) invitePassword(codeHash []byte, password string) (string, error) {
	if password == "" {
		return "", nil
	}
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM invites WHERE code_hash = ?`, codeHash).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return "", control.ErrNotFound("invite code not recognised")
	}
	if err != nil {
		return "", err
	}
	if err := checkPassword(password); err != nil {
		return "", err
	}
	return hashPassword(password)
}

// setInvitePasswordTx stores the password chosen while redeeming a code. The
// code of another device must not replace the password of the account.
func setInvitePasswordTx(tx *sql.Tx, uid, hash string) error {
	if hash == "" {
		return nil
	}
	res, err := tx.Exec(`UPDATE users SET password_hash = ? WHERE uid = ? AND password_hash = ''`, hash, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return control.ErrInvalidArg("this account already has a password; leave the password empty to use the code")
	}
	return nil
}

// pruneFailures keeps the failures inside the window. It reuses the array.
func pruneFailures(fails []time.Time, now time.Time) []time.Time {
	kept := fails[:0]
	for _, at := range fails {
		if now.Sub(at) < redeemFailureWindow {
			kept = append(kept, at)
		}
	}
	return kept
}
