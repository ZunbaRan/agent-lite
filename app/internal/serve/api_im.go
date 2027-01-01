package serve

import (
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/im"
	"agentlite/internal/passport"
)

// The IM routes, /v2/im/*. A team server and a LAN host serve the same ones.
// Only the two knock routes work without a token.

const (
	imMaxMembers    = 500
	imMaxBots       = 100
	imMaxBodyRunes  = 100_000
	imPageDefault   = 200
	imPageMax       = 500
	imKnocksPerMin  = 10
	imKnocksPending = 64
	imKnockKeep     = 30 * 24 * time.Hour
	// imLocalDevice is the device UpsertLocalOwnerForIM issues its token to.
	imLocalDevice = "d-im-local"
)

// imQuerier is *sql.DB or *sql.Tx. The database has one connection, so code
// inside a transaction must only use the transaction.
type imQuerier interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// randomBase32 returns n random lowercase base32 characters.
func randomBase32(n int) (string, error) {
	b := make([]byte, n*5/8+1)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))[:n], nil
}

func unixMilli(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// imCollect reads every row and closes the result set.
func imCollect[T any](q imQuerier, scan func(*sql.Rows) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanString(r *sql.Rows) (v string, err error) {
	err = r.Scan(&v)
	return v, err
}

// ---------- Routing ----------

func (s *Server) handleIM(w http.ResponseWriter, r *http.Request) {
	data, err := s.dispatchIM(r)
	if err != nil {
		writeError(w, err)
		return
	}
	writeOK(w, data)
}

func (s *Server) dispatchIM(r *http.Request) (any, error) {
	m := r.Method
	p := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/v2/im"), "/"), "/")
	unknown := control.ErrNotFound("unknown endpoint: " + m + " " + r.URL.Path)

	if p[0] == "knock" {
		switch len(p) {
		case 1:
			if m != http.MethodPost {
				return nil, methodNotAllowed(m)
			}
			var req im.ContactKnockRequest
			if err := decodeBody(r, &req, false); err != nil {
				return nil, err
			}
			return s.imKnock(req, clientKey(r))
		case 2:
			if m != http.MethodGet {
				return nil, methodNotAllowed(m)
			}
			k, err := imKnockByID(s.db, p[1])
			if err != nil {
				return nil, err
			}
			return s.imKnockRecord(k, true), nil
		}
		return nil, unknown
	}

	id, err := s.authenticate(r)
	if err != nil {
		return nil, err
	}
	switch p[0] {
	case "knocks":
		if !id.admin() {
			return nil, control.ErrForbidden("only an admin can review contact requests")
		}
		switch {
		case len(p) == 1:
			if m != http.MethodGet {
				return nil, methodNotAllowed(m)
			}
			return s.ListIMKnocks()
		case len(p) == 3 && p[2] == "decide":
			if m != http.MethodPost {
				return nil, methodNotAllowed(m)
			}
			var req im.ContactKnockDecision
			if err := decodeBody(r, &req, false); err != nil {
				return nil, err
			}
			return s.decideIMKnock(id.UID, p[1], req.Approve)
		}

	case "directory":
		switch {
		case len(p) == 1:
			if m != http.MethodGet {
				return nil, methodNotAllowed(m)
			}
			return s.imDirectory(id)
		case len(p) == 2 && p[1] == "bots":
			if m != http.MethodPut {
				return nil, methodNotAllowed(m)
			}
			var req im.PublishBotsRequest
			if err := decodeBody(r, &req, false); err != nil {
				return nil, err
			}
			return s.imPublishBots(id, req.Bots)
		}

	case "conversations":
		switch {
		case len(p) == 1:
			switch m {
			case http.MethodGet:
				return s.imConversations(id)
			case http.MethodPost:
				var req im.CreateConversationRequest
				if err := decodeBody(r, &req, false); err != nil {
					return nil, err
				}
				return s.imCreateConversation(id, req)
			}
			return nil, methodNotAllowed(m)
		case len(p) == 3 && p[2] == "members":
			if m != http.MethodPatch {
				return nil, methodNotAllowed(m)
			}
			var req im.UpdateMembersRequest
			if err := decodeBody(r, &req, false); err != nil {
				return nil, err
			}
			return s.imUpdateMembers(id, p[1], req)
		case len(p) == 3 && p[2] == "messages":
			switch m {
			case http.MethodGet:
				return s.imMessages(id, p[1], r)
			case http.MethodPost:
				var req im.SendMessageRequest
				if err := decodeBody(r, &req, false); err != nil {
					return nil, err
				}
				return s.imSend(id, p[1], req)
			}
			return nil, methodNotAllowed(m)
		case len(p) == 3 && p[2] == "read":
			if m != http.MethodPost {
				return nil, methodNotAllowed(m)
			}
			var req im.ReadReceiptRequest
			if err := decodeBody(r, &req, false); err != nil {
				return nil, err
			}
			return s.imRead(id, p[1], req.ReadSeq)
		}
	}
	return nil, unknown
}

// notifyIM tells the connections of uids that something of kind changed.
func (s *Server) notifyIM(uids []string, kind, ref string, seq int64) {
	f := wire.New(wire.TypeChanged, wire.Changed{Kind: kind, ID: ref, Seq: uint64(seq)})
	f.Seq = uint64(seq)
	s.hub.send(uids, f)
}

// ---------- Knocks ----------

// imKnockRow is one im_knocks row.
type imKnockRow struct {
	im.ContactKnockRecord
	devicePub string
	ecdhPub   string
}

const imKnockCols = `id, person_id, device_id, device_pub, display_name, handle, avatar_color, note, callback_url, callback_tls_fp,
	remote_ip, ecdh_pub, status, host_x25519, sealed_token, seal_nonce, issued_uid, issued_handle, created_at, decided_at`

func scanIMKnock(scan func(...any) error) (k imKnockRow, err error) {
	var created, decided int64
	err = scan(&k.ID, &k.PersonID, &k.DeviceID, &k.devicePub, &k.DisplayName, &k.Handle, &k.AvatarColor, &k.Note, &k.CallbackURL, &k.CallbackTLSFP,
		&k.RemoteIP, &k.ecdhPub, &k.Status, &k.HostX25519, &k.SealedToken, &k.SealNonce, &k.IssuedUID, &k.IssuedHandle, &created, &decided)
	k.CreatedAt, k.DecidedAt = unixMilli(created), unixMilli(decided)
	return k, err
}

func imKnockByID(q imQuerier, id string) (imKnockRow, error) {
	k, err := scanIMKnock(q.QueryRow(`SELECT `+imKnockCols+` FROM im_knocks WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return k, control.ErrNotFound("no such contact request (it may have expired)")
	}
	return k, err
}

// imKnockRecord is the public form of a row. Only the knocker needs the
// sealed token.
func (s *Server) imKnockRecord(k imKnockRow, sealed bool) im.ContactKnockRecord {
	rec := k.ContactKnockRecord
	rec.ServerID, rec.ServerName = s.meta.ServerID, s.meta.Name
	if !sealed || rec.Status != im.KnockApproved {
		rec.HostX25519, rec.SealedToken, rec.SealNonce = "", "", ""
	}
	return rec
}

func (s *Server) imKnock(req im.ContactKnockRequest, ip string) (im.ContactKnockRecord, error) {
	var none im.ContactKnockRecord
	if _, ok := s.takeAttempt("im-knock:"+ip, imKnocksPerMin); !ok {
		return none, tooManyAttempts()
	}
	now := s.now()
	info, err := im.VerifyKnockRequest(req, s.meta.ServerID, now)
	if err != nil {
		return none, control.ErrUnauthorized("the contact request does not verify: " + err.Error())
	}
	name := clip(req.DisplayName, 80)
	if name == "" {
		name = clip(req.Handle, 80)
	}
	if name == "" {
		name = info.PersonID
	}
	var row imKnockRow
	err = s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM im_knocks WHERE created_at < ?`, now.Add(-imKnockKeep).UnixMilli()); err != nil {
			return err
		}
		// Every knock has its own key, so a key seen before is a replay.
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM im_knocks WHERE ecdh_pub = ?`, req.EphemeralX25519).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return control.ErrBusy("this contact request was already received")
		}
		// One open knock per device: knocking again renews it.
		var knockID string
		err := tx.QueryRow(`SELECT id FROM im_knocks WHERE person_id = ? AND device_id = ? AND status = 'pending'`, info.PersonID, info.DeviceID).Scan(&knockID)
		if errors.Is(err, sql.ErrNoRows) {
			if err := tx.QueryRow(`SELECT COUNT(*) FROM im_knocks WHERE status = 'pending'`).Scan(&n); err != nil {
				return err
			}
			if n >= imKnocksPending {
				return &control.APIError{Status: http.StatusTooManyRequests, Code: control.CodeBusy, Message: "too many contact requests are waiting here"}
			}
			tail, err := randomBase32(24)
			if err != nil {
				return err
			}
			knockID = "knock-" + tail
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO im_knocks
			(id, person_id, device_id, device_pub, display_name, handle, avatar_color, note, callback_url, callback_tls_fp, remote_ip, ecdh_pub, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)`,
			knockID, info.PersonID, info.DeviceID, req.DevicePub, name, clip(normalizeHandle(req.Handle), 24), clip(req.AvatarColor, 32),
			clip(req.Note, 500), clip(req.CallbackURL, 500), clip(req.CallbackTLSFP, 128), ip, req.EphemeralX25519, now.UnixMilli()); err != nil {
			return err
		}
		row, err = imKnockByID(tx, knockID)
		return err
	})
	if err != nil {
		return none, err
	}
	s.notifyIMAdmins(row.ID)
	return s.imKnockRecord(row, false), nil
}

func (s *Server) notifyIMAdmins(knockID string) {
	admins, err := imCollect(s.db, scanString, `SELECT uid FROM users WHERE role = 'admin' AND status = 'active'`)
	if err != nil {
		s.logf("im: list admins: %v", err)
		return
	}
	s.notifyIM(admins, wire.KindIMKnocks, knockID, 0)
}

// ListIMKnocks returns the contact requests this server holds, newest first.
func (s *Server) ListIMKnocks() ([]im.ContactKnockRecord, error) {
	return imCollect(s.db, func(r *sql.Rows) (im.ContactKnockRecord, error) {
		k, err := scanIMKnock(r.Scan)
		return s.imKnockRecord(k, false), err
	}, `SELECT `+imKnockCols+` FROM im_knocks ORDER BY created_at DESC, id`)
}

// DecideIMKnock approves or denies a contact request on behalf of the
// server's host. Approving gives the person an account (the one they already
// have, or a new member) and seals a fresh token to the knock's key.
func (s *Server) DecideIMKnock(knockID string, approve bool) (im.ContactKnockRecord, error) {
	return s.decideIMKnock("server", knockID, approve)
}

func (s *Server) decideIMKnock(actor, knockID string, approve bool) (im.ContactKnockRecord, error) {
	now := s.now()
	want := im.KnockDenied
	if approve {
		want = im.KnockApproved
	}
	var k imKnockRow
	err := s.inTx(func(tx *sql.Tx) error {
		var err error
		if k, err = imKnockByID(tx, strings.TrimSpace(knockID)); err != nil {
			return err
		}
		switch k.Status {
		case want:
			return nil
		case im.KnockPending:
		default:
			return control.ErrBusy("this contact request was already " + k.Status)
		}
		k.Status, k.DecidedAt = want, now.UTC()
		if approve {
			if err := s.admitKnockerTx(tx, &k, now); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE im_knocks SET status = ?, host_x25519 = ?, sealed_token = ?, seal_nonce = ?, issued_uid = ?, issued_handle = ?, decided_at = ? WHERE id = ?`,
			k.Status, k.HostX25519, k.SealedToken, k.SealNonce, k.IssuedUID, k.IssuedHandle, now.UnixMilli(), k.ID); err != nil {
			return err
		}
		return auditTx(tx, now, actor, "im.knock."+want, k.PersonID, k.ID)
	})
	if err != nil {
		return im.ContactKnockRecord{}, err
	}
	s.notifyIMAdmins(k.ID)
	if approve {
		s.notifyIM(s.hub.online(), wire.KindIM, "directory", 0)
	}
	return s.imKnockRecord(k, false), nil
}

// admitKnockerTx gives the person of k an account, a device and a token, and
// seals the token into k.
func (s *Server) admitKnockerTx(tx *sql.Tx, k *imKnockRow, now time.Time) error {
	who, found, err := memberByTx(tx, "person_id", k.PersonID)
	if err != nil {
		return err
	}
	if found && who.Status != statusActive {
		return control.ErrForbidden("the account of this person is disabled")
	}
	if !found {
		handle, ok := passport.NormalizeHandle(k.Handle)
		if !ok {
			handle = deriveHandle(k.DisplayName)
		}
		if handle == SuperAdminHandle || !handleRE.MatchString(handle) {
			handle = "p_" + strings.TrimPrefix(k.PersonID, "p-")[:4]
		}
		if handle, err = freeHandleTx(tx, handle); err != nil {
			return err
		}
		if who.identity, err = createUserTx(tx, k.DisplayName, handle, roleMember, now); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE users SET person_id = ? WHERE uid = ?`, k.PersonID, who.UID); err != nil {
			return err
		}
	}

	// A device this person already uses here keeps its other tokens (it may
	// share projects with this host), so it does not go through
	// upsertDeviceTx, which revokes them. A device ID that belongs to another
	// account is left alone.
	deviceID := k.DeviceID
	var owner string
	err = tx.QueryRow(`SELECT uid FROM devices WHERE device_id = ?`, deviceID).Scan(&owner)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if owner != who.UID {
		if owner != "" || !deviceIDRE.MatchString(deviceID) {
			deviceID = "d-im-" + k.ID
		}
		if deviceID, err = upsertDeviceTx(tx, who.UID, deviceID, k.DisplayName, "", "", now); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE devices SET pubkey = ? WHERE device_id = ?`, k.devicePub, deviceID); err != nil {
		return err
	}
	token, err := issueTokenTx(tx, who.UID, deviceID, now)
	if err != nil {
		return err
	}
	k.IssuedUID, k.IssuedHandle = who.UID, who.Handle
	k.HostX25519, k.SealedToken, k.SealNonce, err = im.SealKnockToken(k.ID, k.ecdhPub, token)
	return err
}

// UpsertLocalOwnerForIM makes sure the person who runs this server has an
// admin account on it and returns a token for the app's own loopback
// connection. Each call replaces the token of the call before it; tokens of
// other devices, and of the project share, are not touched.
func (s *Server) UpsertLocalOwnerForIM(personID, handle, displayName string) (uid, token string, err error) {
	h, ok := passport.NormalizeHandle(handle)
	if !ok {
		h = "" // derived from the display name
	}
	res, err := s.EnsureLocalAdmin(LocalAdmin{
		DisplayName: displayName, Handle: h, PersonID: personID,
		DeviceID: imLocalDevice, DeviceName: "Agent Lite IM", AppVersion: control.AppVersion,
	})
	if err != nil {
		return "", "", err
	}
	if name := clip(displayName, 80); name != "" && name != res.DisplayName {
		if _, err := s.db.Exec(`UPDATE users SET display_name = ? WHERE uid = ?`, name, res.UID); err != nil {
			return "", "", err
		}
	}
	return res.UID, res.Token, nil
}

// ---------- Directory ----------

func (s *Server) imDirectory(id identity) (im.DirectoryResponse, error) {
	out := im.DirectoryResponse{ServerID: s.meta.ServerID, ServerName: s.meta.Name, LANOnly: s.opts.LANOnly}
	online := s.onlineUsers()
	people, err := imCollect(s.db, func(r *sql.Rows) (p im.DirectoryPerson, err error) {
		err = r.Scan(&p.UID, &p.PersonID, &p.Handle, &p.DisplayName, &p.Role)
		p.Online, p.IsSelf = online[p.UID], p.UID == id.UID
		return p, err
	}, `SELECT uid, person_id, handle, display_name, role FROM users WHERE status = 'active' ORDER BY display_name, uid`)
	if err != nil {
		return out, err
	}
	bots, err := imCollect(s.db, func(r *sql.Rows) (b im.ExposedBotCard, err error) {
		err = r.Scan(&b.OwnerUID, &b.BotID, &b.Name, &b.Handle, &b.Role, &b.Mascot, &b.AvatarSeed)
		return b, err
	}, `SELECT uid, bot_id, name, handle, role, mascot, avatar_seed FROM im_exposed_bots ORDER BY name, bot_id`)
	if err != nil {
		return out, err
	}
	byOwner := map[string][]im.ExposedBotCard{}
	for _, b := range bots {
		byOwner[b.OwnerUID] = append(byOwner[b.OwnerUID], b)
	}
	for i := range people {
		p := &people[i]
		p.ExposedBots = byOwner[p.UID]
		for j := range p.ExposedBots {
			b := &p.ExposedBots[j]
			b.OwnerPersonID, b.OwnerHandle, b.OwnerName = p.PersonID, p.Handle, p.DisplayName
		}
	}
	out.People = people
	return out, nil
}

func (s *Server) imPublishBots(id identity, bots []im.ExposedBotCard) (im.PublishBotsRequest, error) {
	out := im.PublishBotsRequest{Bots: []im.ExposedBotCard{}}
	if len(bots) > imMaxBots {
		return out, control.ErrInvalidArg("too many exposed bots")
	}
	seen := map[string]bool{}
	for _, b := range bots {
		b.BotID = strings.TrimSpace(b.BotID)
		if b.BotID == "" || len(b.BotID) > 128 || strings.ContainsAny(b.BotID, "/|:") {
			return out, control.ErrInvalidArg("every exposed bot needs a valid bot_id")
		}
		if seen[b.BotID] {
			return out, control.ErrInvalidArg("bot " + b.BotID + " is listed twice")
		}
		seen[b.BotID] = true
		b.Name, b.Handle = clip(b.Name, 80), clip(normalizeHandle(b.Handle), 64)
		if b.Handle == "" {
			b.Handle = strings.ToLower(b.BotID)
		}
		if b.Name == "" {
			b.Name = b.Handle
		}
		out.Bots = append(out.Bots, im.ExposedBotCard{
			OwnerUID: id.UID, OwnerHandle: id.Handle, OwnerName: id.DisplayName,
			BotID: b.BotID, Name: b.Name, Handle: b.Handle,
			Role: clip(b.Role, 200), Mascot: clip(b.Mascot, 200), AvatarSeed: clip(b.AvatarSeed, 200),
		})
	}
	now := s.now().UnixMilli()
	err := s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM im_exposed_bots WHERE uid = ?`, id.UID); err != nil {
			return err
		}
		for _, b := range out.Bots {
			if _, err := tx.Exec(`INSERT INTO im_exposed_bots (uid, bot_id, name, handle, role, mascot, avatar_seed, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				id.UID, b.BotID, b.Name, b.Handle, b.Role, b.Mascot, b.AvatarSeed, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	s.notifyIM(s.hub.online(), wire.KindIM, "directory", 0)
	return out, nil
}

// ---------- Conversations ----------

// imResolveUser finds an active user by uid, @handle or passport PersonID.
func imResolveUser(q imQuerier, ref string) (memberRow, error) {
	ref = strings.TrimSpace(ref)
	where, arg := "uid = ?", ref
	switch {
	case ref == "":
		return memberRow{}, control.ErrInvalidArg("a user is required")
	case strings.HasPrefix(ref, "@"):
		where, arg = "handle = ?", normalizeHandle(ref)
	case passport.ValidPersonID(ref):
		where = "person_id = ?"
	}
	var u memberRow
	err := q.QueryRow(`SELECT uid, handle, display_name, role, status, person_id FROM users WHERE `+where+` AND status = 'active'`, arg).
		Scan(&u.UID, &u.Handle, &u.DisplayName, &u.Role, &u.Status, &u.PersonID)
	if errors.Is(err, sql.ErrNoRows) {
		return u, control.ErrNotFound("user not found: " + ref)
	}
	return u, err
}

func imMembers(q imQuerier, convID string, online map[string]bool) ([]im.Member, error) {
	return imCollect(q, func(r *sql.Rows) (m im.Member, err error) {
		var joined int64
		var userHandle, userName, personID string
		if err = r.Scan(&m.Kind, &m.UID, &m.BotID, &m.DisplayName, &m.Handle, &m.Role, &m.ReadSeq, &joined, &userHandle, &userName, &personID); err != nil {
			return m, err
		}
		if m.Kind == "bot" {
			m.OwnerHandle, m.OwnerName = "@"+userHandle, userName
		} else {
			m.Handle, m.DisplayName = userHandle, userName
		}
		m.PersonID, m.Online, m.JoinedAt = personID, online[m.UID], unixMilli(joined)
		return m, nil
	}, `SELECT m.kind, m.uid, m.bot_id, m.display_name, m.handle, m.role, m.read_seq, m.joined_at, u.handle, u.display_name, u.person_id
		FROM im_members m JOIN users u ON u.uid = m.uid WHERE m.conv_id = ? ORDER BY m.joined_at, m.kind DESC, m.seat_key`, convID)
}

func imMemberUIDs(members []im.Member) []string {
	out := make([]string, 0, len(members))
	for _, m := range members {
		out = append(out, m.UID)
	}
	return out
}

// imSeats loads the members of convID and checks that uid has a seat: their
// own, or (unless human is set) one of their Bots'.
func imSeats(q imQuerier, convID, uid string, human bool) (kind string, lastSeq int64, members []im.Member, err error) {
	err = q.QueryRow(`SELECT kind, last_seq FROM im_conversations WHERE id = ?`, convID).Scan(&kind, &lastSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, nil, control.ErrNotFound("conversation not found: " + convID)
	}
	if err != nil {
		return "", 0, nil, err
	}
	if members, err = imMembers(q, convID, nil); err != nil {
		return "", 0, nil, err
	}
	for _, m := range members {
		if m.UID == uid && (!human || m.Kind == "person") {
			return kind, lastSeq, members, nil
		}
	}
	return "", 0, nil, control.ErrForbidden("you are not a member of this conversation")
}

// imCurrent leaves out the summaries of an exchange that a later summary of
// the same exchange replaces. m is the im_messages row.
const imCurrent = `NOT (m.kind = 'exchange_summary' AND m.exchange_id <> '' AND EXISTS (
	SELECT 1 FROM im_messages n WHERE n.conv_id = m.conv_id AND n.exchange_id = m.exchange_id AND n.kind = 'exchange_summary' AND n.seq > m.seq))`

// imConversation describes a conversation as uid sees it.
func (s *Server) imConversation(q imQuerier, convID, uid string, online map[string]bool) (im.Conversation, error) {
	c := im.Conversation{HomeServerID: s.meta.ServerID, HomeRoute: "server"}
	if s.opts.LANOnly {
		c.HomeRoute = "lan"
	}
	var created, updated int64
	err := q.QueryRow(`SELECT id, kind, title, backing_project_id, created_by, last_seq, last_preview, last_sender, created_at, updated_at
		FROM im_conversations WHERE id = ?`, convID).
		Scan(&c.ID, &c.Kind, &c.Title, &c.BackingProjID, &c.CreatedBy, &c.LastSeq, &c.LastPreview, &c.LastSender, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return c, control.ErrNotFound("conversation not found: " + convID)
	}
	if err != nil {
		return c, err
	}
	c.CreatedAt, c.UpdatedAt = unixMilli(created), unixMilli(updated)
	if c.Members, err = imMembers(q, convID, online); err != nil {
		return c, err
	}
	var other, bot, botOwner string
	for _, m := range c.Members {
		if m.UID == uid && m.ReadSeq > c.ReadSeq {
			c.ReadSeq = m.ReadSeq
		}
		if m.Kind == "bot" {
			bot, botOwner = m.DisplayName, m.UID
		} else if m.UID != uid {
			other = m.DisplayName
		}
	}
	if c.Kind == im.ConvDM {
		// A DM is named after whoever is on the other side.
		c.Title = other
		if bot != "" && (botOwner != uid || other == "") {
			c.Title = bot
		}
	}
	err = q.QueryRow(`SELECT COUNT(*) FROM im_messages m WHERE m.conv_id = ? AND m.lane = 'chat' AND m.seq > ? AND m.sender_uid <> ? AND `+imCurrent,
		convID, c.ReadSeq, uid).Scan(&c.UnreadCount)
	return c, err
}

func (s *Server) imConversations(id identity) (im.ConversationsResponse, error) {
	out := im.ConversationsResponse{ServerID: s.meta.ServerID, Conversations: []im.Conversation{}}
	ids, err := imCollect(s.db, scanString, `SELECT id FROM im_conversations
		WHERE id IN (SELECT conv_id FROM im_members WHERE uid = ?) ORDER BY updated_at DESC, id`, id.UID)
	if err != nil {
		return out, err
	}
	online := s.onlineUsers()
	for _, convID := range ids {
		c, err := s.imConversation(s.db, convID, id.UID, online)
		if err != nil {
			return out, err
		}
		out.Conversations = append(out.Conversations, c)
	}
	return out, nil
}

func imSeatPersonTx(tx *sql.Tx, convID, uid, role string, readSeq, now int64) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO im_members (conv_id, seat_key, kind, uid, role, read_seq, joined_at) VALUES (?, ?, 'person', ?, ?, ?, ?)`,
		convID, "u:"+uid, uid, role, readSeq, now)
	return err
}

// imSeatBotTx seats a Bot. It must be exposed by its owner, or be the
// caller's own.
func imSeatBotTx(tx *sql.Tx, convID, callerUID string, b im.Member, readSeq, now int64) error {
	botID := strings.TrimSpace(b.BotID)
	if botID == "" || len(botID) > 128 {
		return control.ErrInvalidArg("a bot seat needs a bot_id")
	}
	var name, handle string
	err := tx.QueryRow(`SELECT name, handle FROM im_exposed_bots WHERE uid = ? AND bot_id = ?`, b.UID, botID).Scan(&name, &handle)
	if errors.Is(err, sql.ErrNoRows) {
		if b.UID != callerUID {
			return control.ErrForbidden("bot " + botID + " is not exposed by its owner")
		}
		name, handle = clip(b.DisplayName, 80), clip(normalizeHandle(b.Handle), 64)
		if handle == "" {
			handle = strings.ToLower(botID)
		}
		if name == "" {
			name = handle
		}
	} else if err != nil {
		return err
	}
	seat := im.Member{Kind: "bot", UID: b.UID, BotID: botID}
	_, err = tx.Exec(`INSERT OR IGNORE INTO im_members (conv_id, seat_key, kind, uid, bot_id, display_name, handle, role, read_seq, joined_at)
		VALUES (?, ?, 'bot', ?, ?, ?, ?, 'member', ?, ?)`, convID, seat.SeatKey(), b.UID, botID, name, handle, readSeq, now)
	return err
}

func (s *Server) imCreateConversation(id identity, req im.CreateConversationRequest) (im.Conversation, error) {
	if req.HomeServerID != "" && req.HomeServerID != s.meta.ServerID {
		return im.Conversation{}, control.ErrInvalidArg("this conversation belongs on another server")
	}
	online := s.onlineUsers()
	now := s.now().UnixMilli()
	var conv im.Conversation
	created := true
	err := s.inTx(func(tx *sql.Tx) error {
		var convID string
		var err error
		switch req.Kind {
		case im.ConvDM:
			convID, created, err = imOpenDMTx(tx, id, req, now)
		case im.ConvGroup:
			convID, err = imCreateGroupTx(tx, id, req, now)
		default:
			err = control.ErrInvalidArg("kind must be dm or group")
		}
		if err != nil {
			return err
		}
		conv, err = s.imConversation(tx, convID, id.UID, online)
		return err
	})
	if err != nil {
		return im.Conversation{}, err
	}
	if created {
		s.notifyIM(imMemberUIDs(conv.Members), wire.KindIM, conv.ID, 0)
	}
	return conv, nil
}

func imOpenDMTx(tx *sql.Tx, id identity, req im.CreateConversationRequest, now int64) (convID string, created bool, err error) {
	ref := req.PeerUID
	if strings.TrimSpace(ref) == "" {
		ref = req.PeerPersonID
	}
	peer, err := imResolveUser(tx, ref)
	if err != nil {
		return "", false, err
	}
	botID := strings.TrimSpace(req.PeerBotID)
	if peer.UID == id.UID && botID == "" {
		return "", false, control.ErrInvalidArg("you cannot open a conversation with yourself")
	}
	pair := []string{id.UID, peer.UID}
	sort.Strings(pair)
	key := pair[0] + "|" + pair[1]
	if botID != "" {
		// With the owner: two people may each have a Bot of the same ID.
		key += "|bot:" + peer.UID + ":" + botID
	}
	err = tx.QueryRow(`SELECT id FROM im_conversations WHERE dm_key = ?`, key).Scan(&convID)
	if err == nil {
		return convID, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	tail, err := randomBase32(10)
	if err != nil {
		return "", false, err
	}
	convID = "dm-" + tail
	if _, err := tx.Exec(`INSERT INTO im_conversations (id, kind, dm_key, created_by, created_at, updated_at) VALUES (?, 'dm', ?, ?, ?, ?)`,
		convID, key, id.UID, now, now); err != nil {
		return "", false, err
	}
	for _, uid := range pair {
		if err := imSeatPersonTx(tx, convID, uid, roleMember, 0, now); err != nil {
			return "", false, err
		}
	}
	if botID != "" {
		if err := imSeatBotTx(tx, convID, id.UID, im.Member{UID: peer.UID, BotID: botID}, 0, now); err != nil {
			return "", false, err
		}
	}
	return convID, true, nil
}

func imCreateGroupTx(tx *sql.Tx, id identity, req im.CreateConversationRequest, now int64) (string, error) {
	if len(req.MemberUIDs)+len(req.BotSeats) > imMaxMembers {
		return "", control.ErrInvalidArg("too many members")
	}
	tail, err := randomBase32(10)
	if err != nil {
		return "", err
	}
	convID := "imgrp-" + tail
	title := clip(req.Title, 120)
	if title == "" {
		title = clip(id.DisplayName, 80) + " 的群聊"
	}
	if _, err := tx.Exec(`INSERT INTO im_conversations (id, kind, title, created_by, created_at, updated_at) VALUES (?, 'group', ?, ?, ?, ?)`,
		convID, title, id.UID, now, now); err != nil {
		return "", err
	}
	if err := imSeatPersonTx(tx, convID, id.UID, "owner", 0, now); err != nil {
		return "", err
	}
	return convID, imAddSeatsTx(tx, convID, id.UID, req.MemberUIDs, req.BotSeats, 0, now)
}

func imAddSeatsTx(tx *sql.Tx, convID, callerUID string, people []string, bots []im.Member, readSeq, now int64) error {
	for _, ref := range people {
		u, err := imResolveUser(tx, ref)
		if err != nil {
			return err
		}
		if err := imSeatPersonTx(tx, convID, u.UID, roleMember, readSeq, now); err != nil {
			return err
		}
	}
	for _, b := range bots {
		if strings.TrimSpace(b.UID) == "" {
			b.UID = callerUID
		}
		owner, err := imResolveUser(tx, b.UID)
		if err != nil {
			return err
		}
		b.UID = owner.UID
		if err := imSeatBotTx(tx, convID, callerUID, b, readSeq, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) imUpdateMembers(id identity, convID string, req im.UpdateMembersRequest) (im.Conversation, error) {
	online := s.onlineUsers()
	now := s.now().UnixMilli()
	var conv im.Conversation
	var notify []string
	err := s.inTx(func(tx *sql.Tx) error {
		kind, lastSeq, before, err := imSeats(tx, convID, id.UID, true)
		if err != nil {
			return err
		}
		if kind != im.ConvGroup {
			return control.ErrInvalidArg("only a group's members can be changed")
		}
		if len(before)+len(req.AddUIDs)+len(req.AddBots) > imMaxMembers {
			return control.ErrInvalidArg("too many members")
		}
		notify = imMemberUIDs(before)
		// Newcomers start with nothing unread.
		if err := imAddSeatsTx(tx, convID, id.UID, req.AddUIDs, req.AddBots, lastSeq, now); err != nil {
			return err
		}
		for _, ref := range req.RemoveUIDs {
			uid := strings.TrimSpace(ref)
			if strings.HasPrefix(uid, "@") || passport.ValidPersonID(uid) {
				u, err := imResolveUser(tx, uid)
				if err != nil {
					return err
				}
				uid = u.UID
			}
			// Their Bots leave with them: a Bot's seat lets its owner read.
			if _, err := tx.Exec(`DELETE FROM im_members WHERE conv_id = ? AND uid = ?`, convID, uid); err != nil {
				return err
			}
		}
		for _, key := range req.RemoveBotKeys {
			uid, botID, ok := strings.Cut(key, "/")
			if !ok || botID == "" {
				return control.ErrInvalidArg(`remove_bot_keys are "<owner_uid>/<bot_id>"`)
			}
			if _, err := tx.Exec(`DELETE FROM im_members WHERE conv_id = ? AND kind = 'bot' AND uid = ? AND bot_id = ?`, convID, uid, botID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE im_conversations SET updated_at = ? WHERE id = ?`, now, convID); err != nil {
			return err
		}
		conv, err = s.imConversation(tx, convID, id.UID, online)
		return err
	})
	if err != nil {
		return im.Conversation{}, err
	}
	s.notifyIM(append(notify, imMemberUIDs(conv.Members)...), wire.KindIM, convID, conv.LastSeq)
	return conv, nil
}

func (s *Server) imRead(id identity, convID string, readSeq int64) (im.ReadReceiptRequest, error) {
	var out im.ReadReceiptRequest
	err := s.inTx(func(tx *sql.Tx) error {
		_, lastSeq, _, err := imSeats(tx, convID, id.UID, false)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE im_members SET read_seq = MAX(read_seq, ?) WHERE conv_id = ? AND uid = ?`, min(readSeq, lastSeq), convID, id.UID); err != nil {
			return err
		}
		return tx.QueryRow(`SELECT MAX(read_seq) FROM im_members WHERE conv_id = ? AND uid = ?`, convID, id.UID).Scan(&out.ReadSeq)
	})
	if err != nil {
		return out, err
	}
	s.notifyIM([]string{id.UID}, wire.KindIM, convID, 0)
	return out, nil
}

// ---------- Messages ----------

const imMessageCols = `m.conv_id, m.seq, m.msg_id, m.lane, m.kind, m.sender_kind, m.sender_uid, m.sender_person_id, m.sender_handle, m.sender_bot_id,
	m.sender_name, m.body, m.mentions_json, m.wake_targets_json, m.reply_to, m.exchange_id, m.hop, m.collab_json, m.exchange_json, m.attachments_json, m.created_at`

func scanIMMessage(scan func(...any) error) (m im.Message, err error) {
	var mentions, wake, collab, exchange, attachments string
	var created int64
	if err = scan(&m.ConvID, &m.Seq, &m.MsgID, &m.Lane, &m.Kind, &m.SenderKind, &m.SenderUID, &m.SenderPersonID, &m.SenderHandle, &m.SenderBotID,
		&m.SenderName, &m.Body, &mentions, &wake, &m.ReplyTo, &m.ExchangeID, &m.Hop, &collab, &exchange, &attachments, &created); err != nil {
		return m, err
	}
	m.CreatedAt = unixMilli(created)
	for _, f := range []struct {
		raw string
		dst any
	}{{mentions, &m.Mentions}, {wake, &m.WakeTargets}, {collab, &m.Collab}, {exchange, &m.Exchange}, {attachments, &m.Attachments}} {
		if f.raw == "" || f.raw == "[]" {
			continue
		}
		if err = json.Unmarshal([]byte(f.raw), f.dst); err != nil {
			return m, err
		}
	}
	return m, nil
}

// imMessageByID returns the message msgID of a conversation, if there is one.
func imMessageByID(q imQuerier, convID, msgID string) (im.Message, bool, error) {
	m, err := scanIMMessage(q.QueryRow(`SELECT `+imMessageCols+` FROM im_messages m WHERE m.conv_id = ? AND m.msg_id = ?`, convID, msgID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	}
	return m, err == nil, err
}

// imMessages answers GET …/messages: the messages after "since", oldest
// first. LastSeq is read before them, so a client that got fewer than it
// asked for has everything up to LastSeq.
func (s *Server) imMessages(id identity, convID string, r *http.Request) (im.MessagesResponse, error) {
	out := im.MessagesResponse{ConvID: convID}
	_, lastSeq, members, err := imSeats(s.db, convID, id.UID, false)
	if err != nil {
		return out, err
	}
	out.LastSeq = lastSeq
	for _, m := range members {
		if m.UID == id.UID && m.ReadSeq > out.ReadSeq {
			out.ReadSeq = m.ReadSeq
		}
	}
	q := r.URL.Query()
	since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = imPageDefault
	}
	limit = min(limit, imPageMax)
	where, args := `m.conv_id = ? AND m.seq > ? AND `+imCurrent, []any{convID, since}
	switch lane := q.Get("lane"); lane {
	case "", "all":
	case im.LaneChat, im.LaneExchange:
		where, args = where+` AND m.lane = ?`, append(args, lane)
	default:
		return out, control.ErrInvalidArg("lane must be all, chat or exchange")
	}
	if ex := q.Get("exchange_id"); ex != "" {
		where, args = where+` AND m.exchange_id = ?`, append(args, ex)
	}
	out.Messages, err = imCollect(s.db, func(r *sql.Rows) (im.Message, error) { return scanIMMessage(r.Scan) },
		`SELECT `+imMessageCols+` FROM im_messages m WHERE `+where+` ORDER BY m.seq LIMIT ?`, append(args, limit)...)
	return out, err
}

var imMentionRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.])@([A-Za-z0-9_-]+)`)

// imMentions normalizes the mentions of a message: lower case, no "@", no
// repeats. A client that sends none has them read from the text.
func imMentions(given []string, body string) []string {
	if len(given) == 0 {
		for _, m := range imMentionRE.FindAllStringSubmatch(body, imMaxBots) {
			given = append(given, m[1])
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, m := range given {
		if m = clip(normalizeHandle(m), 200); m != "" && !seen[m] && len(out) < imMaxBots {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

// imWakeTargets returns the seats of the Bots a message asks to answer. In a
// group that is only the Bots it mentions, by handle or by seat key. What a
// Bot says in the chat lane wakes nobody, and neither does a message whose
// answer would be over the hop limit.
func imWakeTargets(kind string, members []im.Member, msg im.Message) []string {
	if (msg.SenderKind != im.SenderPerson && msg.Lane != im.LaneExchange) || msg.Hop >= im.MaxHop {
		return nil
	}
	mentioned := map[string]bool{}
	for _, m := range msg.Mentions {
		mentioned[m] = true
	}
	var out []string
	for _, m := range members {
		if m.Kind != "bot" || (m.UID == msg.SenderUID && m.BotID == msg.SenderBotID) {
			continue
		}
		if kind == im.ConvDM || mentioned[strings.ToLower(m.Handle)] || mentioned[strings.ToLower(m.SeatKey())] {
			out = append(out, m.SeatKey())
		}
	}
	return out
}

func imPreview(m im.Message) string {
	text := strings.Join(strings.Fields(m.Body), " ")
	switch {
	case text != "":
	case m.Collab != nil:
		text = "[" + m.Collab.Title + "]"
	case m.Exchange != nil:
		text = m.Exchange.Goal
	case len(m.Attachments) > 0:
		text = "[" + m.Attachments[0].Name + "]"
	}
	return clip(text, 120)
}

// newIMMessage checks a request and fills in the defaults and the sender.
func newIMMessage(id identity, convID string, req im.SendMessageRequest) (im.Message, error) {
	m := im.Message{
		ConvID: convID, MsgID: strings.TrimSpace(req.MsgID), Lane: req.Lane, Kind: req.Kind,
		SenderKind: req.SenderKind, SenderUID: id.UID, SenderHandle: id.Handle,
		Body: req.Body, Mentions: imMentions(req.Mentions, req.Body),
		ReplyTo: strings.TrimSpace(req.ReplyTo), ExchangeID: strings.TrimSpace(req.ExchangeID),
		Collab: req.Collab, Exchange: req.Exchange, Attachments: req.Attachments,
	}
	if m.MsgID == "" {
		m.MsgID = control.NewULID(time.Now())
	}
	if len(m.MsgID) > 128 {
		return m, control.ErrInvalidArg("msg_id is too long")
	}
	if m.Lane == "" {
		m.Lane = im.LaneChat
	}
	if m.Lane != im.LaneChat && m.Lane != im.LaneExchange {
		return m, control.ErrInvalidArg("lane must be chat or exchange")
	}
	switch m.Kind {
	case "":
		m.Kind = im.MsgText
	case im.MsgText, im.MsgCollabCard, im.MsgExchangeSummary, im.MsgSystem:
	default:
		return m, control.ErrInvalidArg("unknown message kind: " + m.Kind)
	}
	if m.ExchangeID == "" && m.Exchange != nil {
		m.ExchangeID = m.Exchange.ExchangeID
	}
	if strings.TrimSpace(m.Body) == "" && m.Collab == nil && m.Exchange == nil && len(m.Attachments) == 0 {
		return m, control.ErrInvalidArg("the message is empty")
	}
	if len([]rune(m.Body)) > imMaxBodyRunes {
		return m, control.ErrInvalidArg("the message is too long")
	}
	name := clip(req.SenderName, 80)
	switch m.SenderKind {
	case "", im.SenderPerson:
		m.SenderKind, m.SenderName = im.SenderPerson, id.DisplayName
	case im.SenderBot:
		if m.SenderBotID = strings.TrimSpace(req.SenderBotID); m.SenderBotID == "" {
			return m, control.ErrInvalidArg("a bot message needs sender_bot_id")
		}
		if m.SenderName = name; name == "" {
			m.SenderName = m.SenderBotID
		}
	case im.SenderAssistant:
		if m.SenderBotID = strings.TrimSpace(req.SenderBotID); m.SenderBotID == "" {
			m.SenderBotID = "liaison"
		}
		if m.SenderName = name; name == "" {
			m.SenderName = clip(id.DisplayName, 60) + " · Assistant"
		}
	default:
		return m, control.ErrInvalidArg("sender_kind must be person, bot or assistant")
	}
	return m, nil
}

// imCheckBotTx checks that the caller's Bot may speak: it has a seat, or it
// answers a message that mentioned it. Between two people (a DM without a
// Bot) either may bring in a Bot of their own.
func imCheckBotTx(tx *sql.Tx, kind string, members []im.Member, msg *im.Message, parent im.Message) error {
	botDM := false
	for _, m := range members {
		if m.Kind != "bot" {
			continue
		}
		botDM = true
		if m.UID == msg.SenderUID && m.BotID == msg.SenderBotID {
			msg.SenderName = m.DisplayName
			return nil
		}
	}
	if kind == im.ConvDM && !botDM {
		return nil
	}
	if len(parent.Mentions) > 0 {
		var name, handle string
		err := tx.QueryRow(`SELECT name, handle FROM im_exposed_bots WHERE uid = ? AND bot_id = ?`, msg.SenderUID, msg.SenderBotID).Scan(&name, &handle)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		for _, m := range parent.Mentions {
			if err == nil && m == strings.ToLower(handle) {
				msg.SenderName = name
				return nil
			}
		}
	}
	return control.ErrForbidden("bot " + msg.SenderBotID + " is not a member of this conversation")
}

func imJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func (s *Server) imSend(id identity, convID string, req im.SendMessageRequest) (im.Message, error) {
	msg, err := newIMMessage(id, convID, req)
	if err != nil {
		return im.Message{}, err
	}
	now := s.now()
	msg.CreatedAt = time.UnixMilli(now.UnixMilli()).UTC()
	var notify []string
	err = s.inTx(func(tx *sql.Tx) error {
		// Only somebody with a seat of their own speaks as a person.
		kind, lastSeq, members, err := imSeats(tx, convID, id.UID, msg.SenderKind == im.SenderPerson)
		if err != nil {
			return err
		}
		old, found, err := imMessageByID(tx, convID, msg.MsgID)
		if err != nil {
			return err
		}
		if found {
			if old.SenderUID != id.UID {
				return control.ErrBusy("msg_id is already used by another sender")
			}
			msg = old
			return nil
		}

		if msg.SenderKind != im.SenderPerson {
			var parent im.Message
			if msg.ReplyTo != "" {
				var ok bool
				if parent, ok, err = imMessageByID(tx, convID, msg.ReplyTo); err != nil {
					return err
				}
				if !ok {
					// Without the parent the chain's depth is unknown.
					return control.ErrInvalidArg("reply_to is not a message of this conversation")
				}
			}
			msg.Hop = max(1, req.Hop, parent.Hop+1)
			if msg.Hop > im.MaxHop {
				return &control.APIError{Status: http.StatusUnprocessableEntity, Code: control.CodeInvalidArg, Message: "im autonomous hop exceeds limit of 3"}
			}
			if msg.SenderKind == im.SenderBot {
				if err := imCheckBotTx(tx, kind, members, &msg, parent); err != nil {
					return err
				}
			}
		}
		if err := tx.QueryRow(`SELECT person_id FROM users WHERE uid = ?`, id.UID).Scan(&msg.SenderPersonID); err != nil {
			return err
		}
		msg.Seq = lastSeq + 1
		msg.WakeTargets = imWakeTargets(kind, members, msg)
		if err := imInsertMessageTx(tx, msg); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE im_conversations SET last_seq = ? WHERE id = ?`, msg.Seq, convID); err != nil {
			return err
		}
		if msg.Lane == im.LaneChat {
			// What two assistants negotiate does not move the chat up the list.
			if _, err := tx.Exec(`UPDATE im_conversations SET last_preview = ?, last_sender = ?, updated_at = ? WHERE id = ?`,
				imPreview(msg), msg.SenderName, now.UnixMilli(), convID); err != nil {
				return err
			}
		}
		if msg.SenderKind == im.SenderPerson {
			if _, err := tx.Exec(`UPDATE im_members SET read_seq = MAX(read_seq, ?) WHERE conv_id = ? AND seat_key = ?`, msg.Seq, convID, "u:"+id.UID); err != nil {
				return err
			}
		}
		notify = imMemberUIDs(members)
		return nil
	})
	if err != nil {
		return im.Message{}, err
	}
	if len(notify) > 0 {
		s.notifyIM(notify, wire.KindIM, convID, msg.Seq)
	}
	return msg, nil
}

func imInsertMessageTx(tx *sql.Tx, m im.Message) error {
	mentions, wake, attachments, collab, exchange := "[]", "[]", "[]", "", ""
	var err error
	for _, f := range []struct {
		set bool
		v   any
		dst *string
	}{
		{len(m.Mentions) > 0, m.Mentions, &mentions},
		{len(m.WakeTargets) > 0, m.WakeTargets, &wake},
		{len(m.Attachments) > 0, m.Attachments, &attachments},
		{m.Collab != nil, m.Collab, &collab},
		{m.Exchange != nil, m.Exchange, &exchange},
	} {
		if !f.set {
			continue
		}
		if *f.dst, err = imJSON(f.v); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`INSERT INTO im_messages (conv_id, seq, msg_id, lane, kind, sender_kind, sender_uid, sender_person_id, sender_handle, sender_bot_id,
		sender_name, body, mentions_json, wake_targets_json, reply_to, exchange_id, hop, collab_json, exchange_json, attachments_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ConvID, m.Seq, m.MsgID, m.Lane, m.Kind, m.SenderKind, m.SenderUID, m.SenderPersonID, m.SenderHandle, m.SenderBotID,
		m.SenderName, m.Body, mentions, wake, m.ReplyTo, m.ExchangeID, m.Hop, collab, exchange, attachments, m.CreatedAt.UnixMilli())
	return err
}
