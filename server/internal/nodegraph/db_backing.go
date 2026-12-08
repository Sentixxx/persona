package nodegraph

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// TreeBacking is the minimal session-tree persistence subset needed by StoreAdapter.
type TreeBacking interface {
	SessionTreeGet(context.Context, string, string) (*proto.SessionTreeNode, error)
	SessionTreeGetByHandle(context.Context, string, string) (*proto.SessionTreeNode, error)
	SessionTreeListAll(context.Context, int) ([]proto.SessionTreeNode, error)
	SessionTreeUpsertRoot(context.Context, proto.SessionTreeRootRequest, ...bool) (proto.SessionTreeNode, error)
	SessionTreeSpawnChild(context.Context, proto.SessionTreeSpawnRequest, ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error)
	SessionTreePatchRuntime(context.Context, proto.SessionTreeRuntimePatch, time.Time, ...proto.SessionTreeEvent) (proto.SessionTreeNode, error)
	SessionTreeReparent(context.Context, proto.SessionTreeReparentRequest) (proto.SessionTreeNode, error)
	SessionTreeReferenceRules(context.Context, sessiontree.NodeKey, ...string) ([]proto.SessionTreeNode, []sessiontree.NodeKey, []sessiontree.NodeKey, error)
}

// ProjectBacking is the minimal project persistence subset needed by StoreAdapter.
type ProjectBacking interface {
	ProjectTreeRoot(context.Context) (sessiontree.NodeKey, error)
	InitializeProjectTree(context.Context, string, string) error
	ListProjects(context.Context) ([]assistantwire.ProjectRecord, error)
	ListProjectAssignments(context.Context, assistantwire.ProjectID, string, string, assistantwire.ProjectSubjectID, int) ([]assistantwire.ProjectAssignment, error)
}

// NewDBBacking builds a dynamic BackingStore over lazy tree/project store accessors and leader lookup.
func NewDBBacking(treeFn func() TreeBacking, projFn func() ProjectBacking, leadersFn func(context.Context) []string) BackingStore {
	return dbBacking{treeFn: treeFn, projFn: projFn, leadersFn: leadersFn}
}

// NewDBBackingWithIndex builds a dynamic BackingStore with unified nodes/connections index access.
func NewDBBackingWithIndex(treeFn func() TreeBacking, projFn func() ProjectBacking, leadersFn func(context.Context) []string, indexFn func() GraphIndexBacking) BackingStore {
	return dbBacking{treeFn: treeFn, projFn: projFn, leadersFn: leadersFn, indexFn: indexFn}
}

type dbBacking struct {
	treeFn    func() TreeBacking
	projFn    func() ProjectBacking
	leadersFn func(context.Context) []string
	indexFn   func() GraphIndexBacking
}

func (b dbBacking) Active() bool {
	return (b.treeFn != nil && b.treeFn() != nil) || (b.indexFn != nil && b.indexFn() != nil)
}

func (b dbBacking) GraphIndex() GraphIndexBacking {
	if b.indexFn == nil {
		return nil
	}
	return b.indexFn()
}

func (b dbBacking) tree() TreeBacking {
	if b.treeFn == nil {
		return nil
	}
	return b.treeFn()
}

func (b dbBacking) project() ProjectBacking {
	if b.projFn == nil {
		return nil
	}
	return b.projFn()
}

func (b dbBacking) GetSessionTreeNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	st := b.tree()
	if st == nil {
		return nil, nil
	}
	return st.SessionTreeGet(ctx, machine, session)
}

func (b dbBacking) GetSessionTreeNodeByHandle(ctx context.Context, machine, handle string) (*proto.SessionTreeNode, error) {
	st := b.tree()
	if st == nil {
		return nil, nil
	}
	return st.SessionTreeGetByHandle(ctx, machine, handle)
}

func (b dbBacking) ListSessionTreeNodes(ctx context.Context, limit int) ([]proto.SessionTreeNode, error) {
	st := b.tree()
	if st == nil {
		return nil, nil
	}
	return st.SessionTreeListAll(ctx, limit)
}

type observedTreeBacking interface {
	SessionTreeInsertObserved(context.Context, proto.SessionTreeNode) (proto.SessionTreeNode, error)
}

func (b dbBacking) UpsertSessionTreeNode(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	st := b.tree()
	if st == nil {
		return node, nil
	}
	existing, err := st.SessionTreeGet(ctx, node.MachineID, node.SessionID)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if existing == nil {
		if node.Observed {
			if obs, ok := st.(observedTreeBacking); ok {
				return obs.SessionTreeInsertObserved(ctx, node)
			}
		}
		pol := node.Policy
		if node.Depth == 0 {
			return st.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
				MachineID: node.MachineID, SessionID: node.SessionID, Kind: node.Kind, Title: node.Title,
				Description: node.Description, Repo: node.Repo, Directories: node.Directories,
				DefaultPool: node.DefaultPool, Zone: node.Zone, Instructions: node.Instructions,
				TodoID: node.TodoID, ProfileArtifact: node.ProfileArtifact, Workspace: node.Workspace, Policy: &pol,
			})
		}
		return st.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
			ParentMachineID: node.ParentMachineID, ParentSessionID: node.ParentSessionID,
			MachineID: node.MachineID, SessionID: node.SessionID, Kind: node.Kind, Title: node.Title,
			Description: node.Description, Repo: node.Repo, Directories: node.Directories,
			DefaultPool: node.DefaultPool, Zone: node.Zone, Instructions: node.Instructions,
			TodoID: node.TodoID, ProfileArtifact: node.ProfileArtifact, Workspace: node.Workspace, Policy: &pol,
		})
	}
	return st.SessionTreePatchRuntime(ctx, RuntimePatchFromSessionNode(node), existing.UpdatedAt)
}

// RuntimePatchFromSessionNode selects the lifecycle fields a graph writer can update on a tree node.
func RuntimePatchFromSessionNode(node proto.SessionTreeNode) proto.SessionTreeRuntimePatch {
	return proto.SessionTreeRuntimePatch{
		Machine: node.MachineID, Session: node.SessionID, State: &node.State,
		Dirty: &node.Workspace.Dirty, ArtifactSummary: &node.ArtifactSummary,
		Hibernated: &node.Hibernated, Hibernating: &node.Hibernating, HibernatedAt: &node.HibernatedAt,
		ResumeHandle: &node.ResumeHandle, RuntimeMachine: &node.RuntimeMachine,
		RetryCount: &node.RetryCount, RetryAfter: &node.RetryAfter, RetryAnchor: &node.RetryAnchor,
		LastError: &node.LastError, LastErrorKind: &node.LastErrorKind,
		FinalFailureNotified: &node.FinalFailureNotified, HandoverArtifact: &node.HandoverArtifact,
		HandoverPending: &node.HandoverPending, HandoverCount: &node.HandoverCount,
		PredecessorRef: &node.PredecessorRef, SuccessorRef: &node.SuccessorRef,
	}
}

func (b dbBacking) ReparentSessionTreeNode(ctx context.Context, machine, session, parentMachine, parentSession string) (proto.SessionTreeNode, error) {
	st := b.tree()
	if st == nil {
		return proto.SessionTreeNode{}, nil
	}
	return st.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{
		MachineID: machine, SessionID: session, NewParentMachineID: parentMachine, NewParentSessionID: parentSession,
	})
}

func (b dbBacking) GetProjectRoot(ctx context.Context) (string, string, error) {
	ps := b.project()
	if ps == nil {
		return "", "", nil
	}
	root, err := ps.ProjectTreeRoot(ctx)
	return root.MachineID, root.SessionID, err
}

func (b dbBacking) SetProjectRoot(ctx context.Context, machine, session string) error {
	ps := b.project()
	if ps == nil {
		return nil
	}
	return ps.InitializeProjectTree(ctx, machine, session)
}

func (b dbBacking) ListProjects(ctx context.Context) ([]assistantwire.ProjectRecord, error) {
	ps := b.project()
	if ps == nil {
		return nil, nil
	}
	return ps.ListProjects(ctx)
}

func (b dbBacking) ListProjectAssignments(ctx context.Context) ([]assistantwire.ProjectAssignment, error) {
	ps := b.project()
	if ps == nil {
		return nil, nil
	}
	projs, err := ps.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	var out []assistantwire.ProjectAssignment
	for _, p := range projs {
		rows, err := ps.ListProjectAssignments(ctx, p.ID, "", "", "", 1000)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

func (b dbBacking) ListLeaderIDs(ctx context.Context) ([]string, error) {
	if b.leadersFn == nil {
		return nil, nil
	}
	return b.leadersFn(ctx), nil
}

func (b dbBacking) ListReferenceEdges(ctx context.Context, srcMachine, srcSession string) ([]nodegraphwire.Connection, error) {
	st := b.tree()
	if st == nil {
		return nil, nil
	}
	_, allowlist, grants, err := st.SessionTreeReferenceRules(ctx, sessiontree.NodeKey{MachineID: srcMachine, SessionID: srcSession})
	if err != nil {
		return nil, err
	}
	src := nodegraphwire.SessionNodeID(srcMachine, srcSession)
	out := make([]nodegraphwire.Connection, 0, len(allowlist)+len(grants))
	for _, dst := range allowlist {
		out = append(out, nodegraphwire.Connection{
			Src: src, Dst: nodegraphwire.SessionNodeID(dst.MachineID, dst.SessionID),
			Kind: nodegraphwire.ConnSiblingShare, Perms: []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermMessage}, Source: nodegraphwire.SourceExplicitBinding,
		})
	}
	for _, dst := range grants {
		out = append(out, nodegraphwire.Connection{
			Src: src, Dst: nodegraphwire.SessionNodeID(dst.MachineID, dst.SessionID),
			Kind: nodegraphwire.ConnQuoteGrant, Perms: []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermMessage}, Source: nodegraphwire.SourceUser,
		})
	}
	return out, nil
}

func (b dbBacking) ListWorkLinks(ctx context.Context) ([]nodegraphwire.Connection, error) {
	st := b.tree()
	if st == nil {
		return nil, nil
	}
	nodes, err := st.SessionTreeListAll(ctx, 2000)
	if err != nil {
		return nil, err
	}
	var out []nodegraphwire.Connection
	for _, n := range nodes {
		if strings.TrimSpace(n.TodoID) == "" {
			continue
		}
		out = append(out, nodegraphwire.Connection{
			Src: nodegraphwire.SessionNodeID(n.MachineID, n.SessionID), Dst: nodegraphwire.TodoNodeID(n.TodoID),
			Kind: nodegraphwire.ConnWorksOn, Source: nodegraphwire.SourceRuntime,
		})
	}
	return out, nil
}

// A legacy backing may only serve graph projections. Kernel mutations require
// the transactional index so their outbox and graph share a commit boundary.
type graphKernelBacking interface {
	CommitGraph(context.Context, CommitRequest, time.Time) (CommitReceipt, error)
	ClaimDueSignals(context.Context, []SignalKind, LeaseOwner, int, time.Duration, time.Time) ([]Delivery, error)
	RetrySignalAfter(context.Context, Claim, time.Duration, string, time.Time) error
	DiscardSignal(context.Context, Claim, SignalState, string, time.Time) error
	ListGraphSignals(context.Context, SignalFilter) ([]Signal, error)
}
