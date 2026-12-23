// Package wire defines the frames a device and a team server exchange over
// the /v2/ws WebSocket. It has no dependencies, so both sides import it.
package wire

import "encoding/json"

// Version is the protocol version carried in every frame.
const Version = 2

// Frame types.
const (
	TypeHello    = "hello"    // device → server, first frame
	TypeWelcome  = "welcome"  // server → device, answer to hello
	TypePing     = "ping"     // device → server, every PingInterval
	TypePong     = "pong"     // server → device
	TypePresence = "presence" // server → device: a co-member came or went
	TypeChanged  = "changed"  // server → device: something changed, fetch it over REST
)

// Kinds of a changed frame.
const (
	KindProject = "project" // files, header or lifecycle of a Team Project
	KindMembers = "members" // membership or roles of a Team Project

	KindSnapshots = "snapshots" // shared snapshots of a Team Project
	KindProposals = "proposals" // proposals waiting for review, or decided
	KindArtifacts = "artifacts" // shared deliverables and their comments
)

// Frame is one WebSocket text message.
type Frame struct {
	V      int             `json:"v"`
	Type   string          `json:"t"`
	ID     string          `json:"id,omitempty"`
	Thread string          `json:"th,omitempty"`
	Seq    uint64          `json:"seq,omitempty"`
	Body   json.RawMessage `json:"b,omitempty"`
}

// Hello is the body of a hello frame.
type Hello struct {
	DeviceID   string `json:"device_id,omitempty"`
	AppVersion string `json:"app_version,omitempty"`
}

// Welcome is the body of a welcome frame.
type Welcome struct {
	ServerID   string `json:"server_id"`
	UID        string `json:"uid"`
	Handle     string `json:"handle"`
	ServerTime int64  `json:"server_time"`
}

// Presence is the body of a presence frame.
type Presence struct {
	UID    string `json:"uid"`
	Handle string `json:"handle"`
	Online bool   `json:"online"`
}

// Changed is the body of a changed frame. It carries no content: the device
// asks the REST API for what is new since the sequence it already has.
type Changed struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Seq  uint64 `json:"seq"`
}

// New builds a frame of type t with body marshalled from body (nil for none).
func New(t string, body any) Frame {
	f := Frame{V: Version, Type: t}
	if body != nil {
		if raw, err := json.Marshal(body); err == nil {
			f.Body = raw
		}
	}
	return f
}

// Decode parses one text message.
func Decode(raw []byte) (Frame, error) {
	var f Frame
	err := json.Unmarshal(raw, &f)
	return f, err
}
