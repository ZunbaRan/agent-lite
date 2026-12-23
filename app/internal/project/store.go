package project

import (
	"context"

	"agentlite/internal/memory"
)

// Store is the collaborative surface for new code. It embeds the backend
// memory.Store already implements and adds what v0.10.1 has no concept of.
type Store interface {
	memory.ProjectBackend

	Info(ctx context.Context, id string) (Info, error)
	List(ctx context.Context, includeArchived bool) ([]Info, error)
	Create(ctx context.Context, in CreateInput) (Info, error) // in.Scope decides local vs server

	// Members (Team Projects; local projects return a single "me" owner).
	Members(ctx context.Context, id string) ([]Member, error)
	SetMember(ctx context.Context, id, uid string, role Role) error
	RemoveMember(ctx context.Context, id, uid string) error

	// Files with optimistic hash checks. expected == "" means "must not exist".
	Manifest(ctx context.Context, id string, since uint64) ([]FileEntry, uint64, error)
	ReadFile(ctx context.Context, id, relPath string) ([]byte, string, error)
	PutFile(ctx context.Context, id, relPath string, data []byte, expected string) (string, error)
	DeleteFile(ctx context.Context, id, relPath, expected string) error
	PutRules(ctx context.Context, id, content, expected string) (string, error)
	PutLinks(ctx context.Context, id string, links []memory.SourceLink, expected string) (string, error)

	// Shared structured data.
	Todos(ctx context.Context, id string) ([]Todo, error)
	ApplyTodoOp(ctx context.Context, id string, op TodoOp) (Todo, error)
	Biz(ctx context.Context, id string) (BizData, string, error) // data, hash
	ApplyBizOp(ctx context.Context, id string, op BizOp) (BizData, error)
	ModuleData(ctx context.Context, id, moduleID string) ([]byte, string, error)
	PutModuleData(ctx context.Context, id, moduleID string, data []byte, expected string) (string, error)

	// Private threads top, shared knowledge bottom.
	Snapshots(ctx context.Context, id string) ([]SnapshotMeta, error)
	Snapshot(ctx context.Context, id, snapID string) (Snapshot, error)
	ShareSnapshot(ctx context.Context, id string, s Snapshot) (SnapshotMeta, error)
	DeleteSnapshot(ctx context.Context, id, snapID string) error
	Proposals(ctx context.Context, id, status string) ([]Proposal, error)
	Propose(ctx context.Context, id string, p Proposal) (Proposal, error)
	DecideProposal(ctx context.Context, id, propID, decision string) (Proposal, error)

	// Prompt (spec section 9).
	Prefix(ctx context.Context, id, rev string) (PrefixBlock, error) // rev == "" → current
}

// Registry picks the implementation per project ID and is the only thing new
// shell code holds.
type Registry interface {
	For(id string) Store // Local, Remote, or Shared
	All() Store          // List/Create across local projects and the connected server
	Me() Member          // current identity; {Handle:"me"} with no server
}

// LocalRegistry is the registry when no server is connected: every project is
// served by one Local store.
type LocalRegistry struct {
	local *Local
}

var _ Registry = (*LocalRegistry)(nil)

// NewLocalRegistry builds the default registry over mem.
func NewLocalRegistry(mem *memory.Store, hooks LocalHooks) *LocalRegistry {
	return &LocalRegistry{local: NewLocal(mem, hooks)}
}

// For returns the local store for every ID.
func (r *LocalRegistry) For(id string) Store { return r.local }

// All returns the local store.
func (r *LocalRegistry) All() Store { return r.local }

// Me returns the local identity: {Handle:"me"} unless the hooks supply one.
func (r *LocalRegistry) Me() Member { return r.local.me() }

// Local returns the underlying local store.
func (r *LocalRegistry) Local() *Local { return r.local }
