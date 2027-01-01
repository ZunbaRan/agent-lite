package artifact

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const maxWidgetJSONDepth = 16

// WidgetStateRecord stores partitioned interaction state for a pinned
// (SessionID, DeliveryID, RevisionID) inline widget instance.
type WidgetStateRecord struct {
	SessionID      string    `json:"session_id"`
	DeliveryID     string    `json:"delivery_id"`
	RevisionID     string    `json:"revision_id"`
	Version        int       `json:"version"`
	Epoch          uint64    `json:"epoch"`
	Seq            uint64    `json:"seq"`
	ModelContent   []byte    `json:"model_content,omitempty"`
	PrivateContent []byte    `json:"private_content,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func validateAndCompactStatePart(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if !utf8.Valid(trimmed) || bytes.IndexByte(trimmed, 0) >= 0 {
		return nil, ErrInvalid
	}
	if len(trimmed) > MaxWidgetStateBytes {
		return nil, ErrTooLarge
	}
	var parsed any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		return nil, ErrInvalid
	}
	var trailing any
	if dec.Decode(&trailing) == nil {
		return nil, ErrInvalid
	}
	if parsed == nil {
		return nil, nil
	}
	if checkJSONDepth(parsed, 0) > maxWidgetJSONDepth {
		return nil, ErrInvalid
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(parsed); err != nil {
		return nil, ErrInvalid
	}
	compacted := bytes.TrimSpace(out.Bytes())
	if len(compacted) > MaxWidgetStateBytes {
		return nil, ErrTooLarge
	}
	return append([]byte(nil), compacted...), nil
}

func checkJSONDepth(v any, depth int) int {
	if depth > maxWidgetJSONDepth+1 {
		return depth
	}
	switch x := v.(type) {
	case map[string]any:
		best := depth + 1
		for _, item := range x {
			if d := checkJSONDepth(item, depth+1); d > best {
				best = d
			}
		}
		return best
	case []any:
		best := depth + 1
		for _, item := range x {
			if d := checkJSONDepth(item, depth+1); d > best {
				best = d
			}
		}
		return best
	default:
		return depth
	}
}

// GetWidgetState loads the persisted state snapshot for (sessionID, deliveryID, revisionID).
func (s *Service) GetWidgetState(sessionID, deliveryID, revisionID string) (WidgetStateRecord, error) {
	if s == nil || s.store == nil || sessionID == "" || deliveryID == "" || revisionID == "" {
		return WidgetStateRecord{}, ErrNotFound
	}
	var rec WidgetStateRecord
	var epoch, seq, updated int64
	err := s.store.db.QueryRow(
		"SELECT version, epoch, seq, model_json, priv_json, updated FROM widget_states WHERE session=? AND delivery=? AND revision=?",
		sessionID, deliveryID, revisionID,
	).Scan(&rec.Version, &epoch, &seq, &rec.ModelContent, &rec.PrivateContent, &updated)
	if err != nil {
		return WidgetStateRecord{}, found(err)
	}
	rec.SessionID = sessionID
	rec.DeliveryID = deliveryID
	rec.RevisionID = revisionID
	if epoch > 0 {
		rec.Epoch = uint64(epoch)
	}
	if seq > 0 {
		rec.Seq = uint64(seq)
	}
	rec.UpdatedAt = instant(updated)
	return rec, nil
}

// SaveWidgetState validates and atomically persists a widget state snapshot
// iff (in.Epoch, in.Seq) is strictly newer than any existing stored pair.
// Late writes from an older epoch or sequence return (false, nil) without error.
func (s *Service) SaveWidgetState(in WidgetStateRecord) (bool, error) {
	if s == nil || s.store == nil {
		return false, ErrInvalid
	}
	sess := strings.TrimSpace(in.SessionID)
	del := strings.TrimSpace(in.DeliveryID)
	rev := strings.TrimSpace(in.RevisionID)
	if sess == "" || del == "" || rev == "" || in.Epoch == 0 || in.Seq == 0 {
		return false, ErrInvalid
	}
	modelBytes, err := validateAndCompactStatePart(in.ModelContent)
	if err != nil {
		return false, err
	}
	privBytes, err := validateAndCompactStatePart(in.PrivateContent)
	if err != nil {
		return false, err
	}
	if len(modelBytes)+len(privBytes) > MaxWidgetStateBytes {
		return false, ErrTooLarge
	}
	ver := in.Version
	if ver <= 0 {
		ver = 1
	}
	ts := now()
	saved := false
	err = s.store.write(func(tx *sql.Tx) error {
		var curEpoch, curSeq int64
		qerr := tx.QueryRow(
			"SELECT epoch, seq FROM widget_states WHERE session=? AND delivery=? AND revision=?",
			sess, del, rev,
		).Scan(&curEpoch, &curSeq)
		if qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
			return qerr
		}
		if qerr == nil {
			ce, cs := uint64(max(int64(0), curEpoch)), uint64(max(int64(0), curSeq))
			if in.Epoch < ce || (in.Epoch == ce && in.Seq <= cs) {
				saved = false
				return nil
			}
		}
		_, werr := tx.Exec(
			`INSERT INTO widget_states(session,delivery,revision,version,epoch,seq,model_json,priv_json,updated)
			 VALUES(?,?,?,?,?,?,?,?,?)
			 ON CONFLICT(session,delivery,revision) DO UPDATE SET
			   version=excluded.version,
			   epoch=excluded.epoch,
			   seq=excluded.seq,
			   model_json=excluded.model_json,
			   priv_json=excluded.priv_json,
			   updated=excluded.updated`,
			sess, del, rev, ver, int64(in.Epoch), int64(in.Seq), modelBytes, privBytes, ts.UnixNano(),
		)
		if werr == nil {
			saved = true
		}
		return werr
	})
	return saved, err
}

// DeleteSessionWidgetStates purges all stored widget states for a deleted/reset session.
func (s *Service) DeleteSessionWidgetStates(sessionID string) error {
	if s == nil || s.store == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	return s.store.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM widget_states WHERE session=?", sessionID)
		return err
	})
}

// DeleteDeliveryWidgetStates purges widget states for specific deliveries (e.g. on rewind).
func (s *Service) DeleteDeliveryWidgetStates(sessionID string, deliveryIDs ...string) error {
	if s == nil || s.store == nil || strings.TrimSpace(sessionID) == "" || len(deliveryIDs) == 0 {
		return nil
	}
	return s.store.write(func(tx *sql.Tx) error {
		for _, id := range deliveryIDs {
			if strings.TrimSpace(id) == "" {
				continue
			}
			if _, err := tx.Exec("DELETE FROM widget_states WHERE session=? AND delivery=?", sessionID, id); err != nil {
				return err
			}
		}
		return nil
	})
}
