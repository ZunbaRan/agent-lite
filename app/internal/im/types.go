// Package im defines the unified AI-Native Instant Messaging data model,
// local client replica + offline outbox, and local-only Whisper Secretary
// (unread triage digest + pre-drafted replies) shared across both Agent Lite
// architectures:
//  1. Dedicated Team Server (:19880)
//  2. Serverless LAN Direct (:19882 LANOnly serve host + :19821 UDP discovery)
package im

import (
	"context"
	"time"
)

// Three non-mixing lanes inside a conversation relationship.
const (
	LaneChat     = "chat"     // visible to all conversation members
	LaneExchange = "exchange" // Agent-to-Agent diplomatic negotiation messages (transparent to both humans, collapsed by default)
)

// Conversation kinds.
const (
	ConvDM    = "dm"    // 1:1 between two people, or between a person and an exposed Bot
	ConvGroup = "group" // multi-person and/or multi-Bot mixed room
)

// Message kinds.
const (
	MsgText            = "text"
	MsgCollabCard      = "collab_card"      // live LanOffice / Artifacts Studio / Project / Readex collaboration card
	MsgExchangeSummary = "exchange_summary" // centered collapsible Liaison exchange summary pill in LaneChat
	MsgSystem          = "system"
)

// Sender kinds.
const (
	SenderPerson    = "person"    // authored by a human clicking Send
	SenderBot       = "bot"       // authored by an addressed specialist Bot (@handle)
	SenderAssistant = "assistant" // authored by a user's Liaison Assistant or Busy Auto-Responder (always visibly badged)
)

// Contact trust states.
const (
	TrustDiscovered = "discovered"  // seen on LAN UDP discovery, not paired yet
	TrustPendingOut = "pending_out" // we knocked, awaiting approval
	TrustPendingIn  = "pending_in"  // they knocked on our LAN host, awaiting our approval
	TrustAccepted   = "accepted"    // mutual Team Server member or approved LAN contact
	TrustBlocked    = "blocked"     // muted & refused
)

// Diplomatic Agent-to-Agent Exchange states.
const (
	ExchangeOpen         = "open"
	ExchangeWaitingHuman = "waiting_human"
	ExchangeAnswered     = "answered"
	ExchangeSettled      = "settled"
	ExchangeStopped      = "stopped"
)

// Anti-loop hop invariants (enforced server-side from parent ReplyTo chain).
const (
	MaxAutoReplyHop = 2
	MaxHop          = 3
)

// Triage categories in the local-only Whisper Secretary.
const (
	TriageDecide = "decide" // needs a decision / approval / scheduling answer
	TriageReply  = "reply"  // direct question or DM awaiting a reply
	TriageFYI    = "fyi"    // status update / informational
)

// ExposedBotCard is the safe public business card of a user's exposed Bot.
// It intentionally excludes SystemPrompt, WorkDir, model credentials, and MCP lists.
type ExposedBotCard struct {
	OwnerUID      string `json:"owner_uid,omitempty"`
	OwnerPersonID string `json:"owner_person_id,omitempty"`
	OwnerHandle   string `json:"owner_handle,omitempty"`
	OwnerName     string `json:"owner_name,omitempty"`
	BotID         string `json:"bot_id"`
	Name          string `json:"name"`
	Handle        string `json:"handle"`
	Role          string `json:"role,omitempty"`
	Mascot        string `json:"mascot,omitempty"`
	AvatarSeed    string `json:"avatar_seed,omitempty"`
}

// DirectoryPerson is one active teammate returned by GET /v2/im/directory.
type DirectoryPerson struct {
	UID         string           `json:"uid"`
	PersonID    string           `json:"person_id,omitempty"`
	Handle      string           `json:"handle"`
	DisplayName string           `json:"display_name"`
	AvatarColor string           `json:"avatar_color,omitempty"`
	Role        string           `json:"role,omitempty"`
	Online      bool             `json:"online"`
	IsSelf      bool             `json:"is_self,omitempty"`
	ExposedBots []ExposedBotCard `json:"exposed_bots,omitempty"`
}

// DirectoryResponse is returned by GET /v2/im/directory.
type DirectoryResponse struct {
	ServerID   string            `json:"server_id"`
	ServerName string            `json:"server_name"`
	LANOnly    bool              `json:"lan_only,omitempty"`
	People     []DirectoryPerson `json:"people"`
}

// PublishBotsRequest updates the caller's exposed Bot cards via PUT /v2/im/directory/bots.
type PublishBotsRequest struct {
	Bots []ExposedBotCard `json:"bots"`
}

// Contact is the unified client-side directory entry for a person across Team
// Server and/or LAN Direct, along with any specialist Bots they expose.
type Contact struct {
	Key         string           `json:"key"`                    // canonical key: PersonID ("p-...") when known, else "srv:<serverID>:<uid>"
	PersonID    string           `json:"person_id,omitempty"`    // cryptographic passport PersonID
	Handle      string           `json:"handle,omitempty"`       // @handle on Team Server or preferred handle on LAN
	DisplayName string           `json:"display_name"`           // human-friendly display name
	AvatarColor string           `json:"avatar_color,omitempty"` // hex swatch
	Trust       string           `json:"trust"`                  // discovered | pending_out | pending_in | accepted | blocked
	Online      bool             `json:"online"`
	Route       string           `json:"route"` // "server" | "lan" | "offline"
	ServerID    string           `json:"server_id,omitempty"`
	ServerUID   string           `json:"server_uid,omitempty"`
	LANAddr     string           `json:"lan_addr,omitempty"` // ip:port of peer's :19882 LAN host or :19820 discovery
	LANServerID string           `json:"lan_server_id,omitempty"`
	KnockID     string           `json:"knock_id,omitempty"`
	ExposedBots []ExposedBotCard `json:"exposed_bots,omitempty"`
	UpdatedAt   time.Time        `json:"updated_at"`
}

// ContactKnockRequest is sent to POST /v2/im/knock on a LAN host (:19882) to
// request per-person contact pairing signed by the requester's Ed25519 passport.
type ContactKnockRequest struct {
	PersonID       string `json:"person_id"`
	DeviceID       string `json:"device_id,omitempty"`
	DevicePub      string `json:"device_pub"`
	DeviceCert     string `json:"device_cert"`
	DisplayName    string `json:"display_name"`
	Handle         string `json:"handle,omitempty"`
	AvatarColor    string `json:"avatar_color,omitempty"`
	Note           string `json:"note,omitempty"`
	CallbackURL    string `json:"callback_url,omitempty"`
	CallbackTLSFP  string `json:"callback_tls_fp,omitempty"`
	EphemeralX25519 string `json:"ephemeral_x25519"` // base64url X25519 pubkey to seal issued token
	Nonce          string `json:"nonce"`
	Sig            string `json:"sig"`
}

// ContactKnockRecord represents one inbound/outbound LAN contact request.
type ContactKnockRecord struct {
	ID            string    `json:"id"`
	PersonID      string    `json:"person_id"`
	DeviceID      string    `json:"device_id,omitempty"`
	DisplayName   string    `json:"display_name"`
	Handle        string    `json:"handle,omitempty"`
	AvatarColor   string    `json:"avatar_color,omitempty"`
	Note          string    `json:"note,omitempty"`
	CallbackURL   string    `json:"callback_url,omitempty"`
	CallbackTLSFP string    `json:"callback_tls_fp,omitempty"`
	RemoteIP      string    `json:"remote_ip,omitempty"`
	Status        string    `json:"status"` // "pending" | "approved" | "denied"
	ServerID      string    `json:"server_id,omitempty"`
	ServerName    string    `json:"server_name,omitempty"`
	HostX25519    string    `json:"host_x25519,omitempty"`
	SealedToken   string    `json:"sealed_token,omitempty"`
	SealNonce     string    `json:"seal_nonce,omitempty"`
	IssuedUID     string    `json:"issued_uid,omitempty"`
	IssuedHandle  string    `json:"issued_handle,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	DecidedAt     time.Time `json:"decided_at,omitempty"`
}

// ContactKnockDecision approves or denies an inbound LAN contact knock.
type ContactKnockDecision struct {
	Approve bool `json:"approve"`
}

// Member is one participant seat (either a human person or a user's exposed Bot)
// inside an IM Conversation.
type Member struct {
	Kind        string    `json:"kind"`                   // "person" | "bot"
	UID         string    `json:"uid"`                    // person's uid, or Bot owner's uid on this home server
	PersonID    string    `json:"person_id,omitempty"`    // passport PersonID when known
	Handle      string    `json:"handle,omitempty"`       // @handle of person or Bot
	BotID       string    `json:"bot_id,omitempty"`       // empty for person; "bot-xxx" for Bot seat
	DisplayName string    `json:"display_name"`           // shown name
	OwnerHandle string    `json:"owner_handle,omitempty"` // populated for Bot seats ("@lu")
	OwnerName   string    `json:"owner_name,omitempty"`   // populated for Bot seats ("Lu")
	Role        string    `json:"role,omitempty"`         // "owner" | "member"
	Online      bool      `json:"online,omitempty"`
	ReadSeq     int64     `json:"read_seq,omitempty"`
	JoinedAt    time.Time `json:"joined_at,omitempty"`
}

// SeatKey returns the unique member key within a conversation ("u:<uid>" or "b:<uid>:<botID>").
func (m Member) SeatKey() string {
	if m.Kind == "bot" && m.BotID != "" {
		return "b:" + m.UID + ":" + m.BotID
	}
	return "u:" + m.UID
}

// Conversation is a 1:1 DM or Mixed Human+Bot Group hosted on one Home server
// (either the Dedicated Team Server :19880 or a LAN peer's :19882 LANOnly host).
type Conversation struct {
	ID            string    `json:"id"`
	Kind          string    `json:"kind"` // "dm" | "group"
	Title         string    `json:"title"`
	HomeServerID  string    `json:"home_server_id,omitempty"`
	HomeRoute     string    `json:"home_route,omitempty"` // "server" | "lan"
	BackingProjID string    `json:"backing_project_id,omitempty"`
	CreatedBy     string    `json:"created_by,omitempty"`
	Members       []Member  `json:"members"`
	LastSeq       int64     `json:"last_seq"`
	ReadSeq       int64     `json:"read_seq"`
	UnreadCount   int       `json:"unread_count"`
	LastPreview   string    `json:"last_preview,omitempty"`
	LastSender    string    `json:"last_sender,omitempty"`
	HasDraft      bool      `json:"has_draft,omitempty"` // populated locally from Whisper Secretary
	Muted         bool      `json:"muted,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// CreateConversationRequest creates or opens an idempotent 1:1 DM, or creates a new Group.
type CreateConversationRequest struct {
	Kind         string   `json:"kind"`                    // "dm" | "group"
	Title        string   `json:"title,omitempty"`         // group title
	HomeServerID string   `json:"home_server_id,omitempty"` // optional explicit host override
	PeerUID      string   `json:"peer_uid,omitempty"`      // for DM: target user UID or @handle
	PeerPersonID string   `json:"peer_person_id,omitempty"`
	PeerBotID    string   `json:"peer_bot_id,omitempty"`   // optional: 1:1 DM directly with peer's exposed Bot
	MemberUIDs   []string `json:"member_uids,omitempty"`   // for group: initial human UIDs / @handles
	BotSeats     []Member `json:"bot_seats,omitempty"`     // for group: initial exposed Bot seats
}

// UpdateMembersRequest adds or removes people or Bot seats in a group conversation.
type UpdateMembersRequest struct {
	AddUIDs       []string `json:"add_uids,omitempty"`
	AddBots       []Member `json:"add_bots,omitempty"`
	RemoveUIDs    []string `json:"remove_uids,omitempty"`
	RemoveBotKeys []string `json:"remove_bot_keys,omitempty"` // "<owner_uid>/<bot_id>"
}

// ConversationsResponse lists conversations visible to the caller.
type ConversationsResponse struct {
	ServerID      string         `json:"server_id,omitempty"`
	Conversations []Conversation `json:"conversations"`
}

// CollabCard embeds a live LanOffice / Artifacts Studio / Project / Readex
// collaboration reference inside an IM message (never carrying raw tokens).
type CollabCard struct {
	ArtifactKind string `json:"artifact_kind"`          // "doc" | "sheet" | "slides" | "canvas" | "whiteboard" | "project" | "readex" | "app"
	ProjectID    string `json:"project_id,omitempty"`   // shared/backing project ID ("t-...")
	ArtifactID   string `json:"artifact_id,omitempty"`  // deliverable/studio artifact ID
	RevisionID   string `json:"revision_id,omitempty"`  // optional snapshot revision
	StudioRoot   string `json:"studio_root,omitempty"`  // optional Studio workspace root ID
	ShareURL     string `json:"share_url,omitempty"`    // optional LAN Studio URL when direct Studio room is shared
	Title        string `json:"title"`
	Summary      string `json:"summary,omitempty"`
	ActivePeers  int    `json:"active_peers,omitempty"`
}

// AttachmentRef references a content-addressed blob in /v2/blobs/{sha256}.
type AttachmentRef struct {
	SHA256   string `json:"sha256"`
	Name     string `json:"name"`
	MimeType string `json:"mime_type,omitempty"`
	Size     int64  `json:"size,omitempty"`
}

// ExchangeMeta holds structured status on a centered MsgExchangeSummary pill.
type ExchangeMeta struct {
	ExchangeID   string   `json:"exchange_id"`
	InitiatorUID string   `json:"initiator_uid,omitempty"`
	TargetUID    string   `json:"target_uid,omitempty"`
	Goal         string   `json:"goal"`
	Questions    []string `json:"questions,omitempty"`
	Conclusion   string   `json:"conclusion,omitempty"`
	State        string   `json:"state"` // open | waiting_human | answered | settled | stopped
	MessageCount int      `json:"message_count,omitempty"`
}

// Message is one immutable ordered entry in an IM Conversation.
type Message struct {
	Seq            int64           `json:"seq"`
	ConvID         string          `json:"conv_id"`
	MsgID          string          `json:"msg_id"`          // client ULID/idempotency ID
	Lane           string          `json:"lane"`            // "chat" | "exchange"
	Kind           string          `json:"kind"`            // "text" | "collab_card" | "exchange_summary" | "system"
	SenderKind     string          `json:"sender_kind"`     // "person" | "bot" | "assistant"
	SenderUID      string          `json:"sender_uid"`      // authenticated user UID on home server
	SenderPersonID string          `json:"sender_person_id,omitempty"`
	SenderHandle   string          `json:"sender_handle,omitempty"`
	SenderBotID    string          `json:"sender_bot_id,omitempty"`
	SenderName     string          `json:"sender_name"`
	Body           string          `json:"body"`
	Mentions       []string        `json:"mentions,omitempty"` // normalized @handles / bot handles
	WakeTargets    []string        `json:"wake_targets,omitempty"`
	ReplyTo        string          `json:"reply_to,omitempty"` // parent MsgID
	ExchangeID     string          `json:"exchange_id,omitempty"`
	Hop            int             `json:"hop,omitempty"` // server-derived autonomous reply depth (0 for human)
	Collab         *CollabCard     `json:"collab,omitempty"`
	Exchange       *ExchangeMeta   `json:"exchange,omitempty"`
	Attachments    []AttachmentRef `json:"attachments,omitempty"`
	DeliveryState  string          `json:"delivery_state,omitempty"` // local replica: ""/"sent" | "queued" | "failed"
	CreatedAt      time.Time       `json:"created_at"`
}

// SendMessageRequest posts a message to POST /v2/im/conversations/{id}/messages.
type SendMessageRequest struct {
	MsgID       string          `json:"msg_id,omitempty"`
	Lane        string          `json:"lane,omitempty"`        // defaults to "chat"
	Kind        string          `json:"kind,omitempty"`        // defaults to "text"
	SenderKind  string          `json:"sender_kind,omitempty"` // defaults to "person"
	SenderBotID string          `json:"sender_bot_id,omitempty"`
	SenderName  string          `json:"sender_name,omitempty"`
	Body        string          `json:"body"`
	Mentions    []string        `json:"mentions,omitempty"`
	ReplyTo     string          `json:"reply_to,omitempty"`
	ExchangeID  string          `json:"exchange_id,omitempty"`
	Hop         int             `json:"hop,omitempty"`
	Collab      *CollabCard     `json:"collab,omitempty"`
	Exchange    *ExchangeMeta   `json:"exchange,omitempty"`
	Attachments []AttachmentRef `json:"attachments,omitempty"`
}

// MessagesResponse is returned by GET /v2/im/conversations/{id}/messages.
type MessagesResponse struct {
	ConvID   string    `json:"conv_id"`
	LastSeq  int64     `json:"last_seq"`
	ReadSeq  int64     `json:"read_seq"`
	Messages []Message `json:"messages"`
}

// ReadReceiptRequest advances the caller's read cursor via POST /v2/im/conversations/{id}/read.
type ReadReceiptRequest struct {
	ReadSeq int64 `json:"read_seq"`
}

// ---------- Local-Only Whisper Secretary & Diplomatic Liaison ----------

// WhisperDraft is a private, local-only pre-drafted reply stored strictly in
// the recipient's local database. It has zero automatic path to any outbox.
type WhisperDraft struct {
	ConvID      string    `json:"conv_id"`
	ConvTitle   string    `json:"conv_title,omitempty"`
	Category    string    `json:"category"` // "decide" | "reply" | "fyi"
	Summary     string    `json:"summary"`
	DraftReply  string    `json:"draft_reply,omitempty"`
	MissingFact string    `json:"missing_fact,omitempty"` // e.g. "周五下午是否有空" -> enables "查一下"
	BasedOnSeq  int64     `json:"based_on_seq"`
	Outdated    bool      `json:"outdated,omitempty"` // true when conv.LastSeq > BasedOnSeq
	Dismissed   bool      `json:"dismissed,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// BusyAutoReplyConfig controls explicit away/focus-mode Assistant reception.
type BusyAutoReplyConfig struct {
	Enabled    bool      `json:"enabled"`
	StatusNote string    `json:"status_note,omitempty"`
	Until      time.Time `json:"until,omitempty"`
}

// SecretarySnapshot summarizes the local-only Whisper Secretary state for UI & CLI.
type SecretarySnapshot struct {
	DecideCount int                 `json:"decide_count"`
	ReplyCount  int                 `json:"reply_count"`
	FYICount    int                 `json:"fyi_count"`
	Items       []WhisperDraft      `json:"items"`
	Busy        BusyAutoReplyConfig `json:"busy"`
	UpdatedAt   time.Time           `json:"updated_at,omitempty"`
}

// LiaisonConsultPrompt is a pending private question from the user's OWN
// Liaison Assistant asking the user for a quick casual answer during an
// active Agent-to-Agent Exchange.
type LiaisonConsultPrompt struct {
	ExchangeID   string    `json:"exchange_id"`
	ConvID       string    `json:"conv_id"`
	FromName     string    `json:"from_name"`
	FromHandle   string    `json:"from_handle,omitempty"`
	Goal         string    `json:"goal"`
	Question     string    `json:"question"`
	QuickOptions []string  `json:"quick_options,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// LiaisonAskRequest starts an Agent-to-Agent diplomatic negotiation from Muse.
type LiaisonAskRequest struct {
	Target    string   `json:"target"` // contact @handle, PersonID, UID, or display name
	Goal      string   `json:"goal"`
	Questions []string `json:"questions"`
	Context   string   `json:"context,omitempty"`
}

// HostConn describes one connected serve endpoint (primary Team Server :19880
// or a paired LAN peer :19882) used by im.Service for adaptive best-fit routing.
type HostConn struct {
	ServerID       string `json:"server_id"`
	ServerName     string `json:"server_name,omitempty"`
	BaseURL        string `json:"base_url"`
	Token          string `json:"token"`
	UID            string `json:"uid"`
	Handle         string `json:"handle,omitempty"`
	DisplayName    string `json:"display_name,omitempty"`
	PersonID       string `json:"person_id,omitempty"`
	TLSFingerprint string `json:"tls_fingerprint,omitempty"`
	Primary        bool   `json:"primary,omitempty"`
	LANOnly        bool   `json:"lan_only,omitempty"`
}

// ApprovedLANPeer is returned when an outbound LAN contact knock is approved
// and its sealed per-person device token has been decrypted locally.
type ApprovedLANPeer struct {
	KnockID        string `json:"knock_id"`
	ServerID       string `json:"server_id"`
	ServerName     string `json:"server_name,omitempty"`
	BaseURL        string `json:"base_url"`
	TLSFingerprint string `json:"tls_fingerprint,omitempty"`
	Token          string `json:"token"`
	UID            string `json:"uid"`
	Handle         string `json:"handle,omitempty"`
	PersonID       string `json:"person_id"`
	DisplayName    string `json:"display_name,omitempty"`
}

// TriageDraftFunc generates a local-only Whisper triage summary and pre-drafted
// reply using a fast auxiliary model without tools.
type TriageDraftFunc func(ctx context.Context, conv Conversation, unread []Message) (category, summary, draftReply, missingFact string, err error)

