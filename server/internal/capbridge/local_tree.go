package capbridge

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func (s *localState) treeNodes() []proto.SessionTreeNode {
	out := make([]proto.SessionTreeNode, 0, len(s.Nodes))
	for n := range maps.Values(s.Nodes) {
		n.Directories = slices.Clone(n.Directories)
		out = append(out, n)
	}
	return out
}

func (b *LocalBackend) Tree(context.Context) (proto.SessionTreeListResponse, error) {
	return sessiontree.ProjectForest(b.state.Load().treeNodes(), nil, proto.SessionTreeQuery{Scope: "all"}), nil
}

func (b *LocalBackend) Node(_ context.Context, ref proto.SessionTreeResumeRequest) (proto.SessionTreeView, error) {
	v, err := sessiontree.ProjectSubtree(b.state.Load().treeNodes(), nil, sessiontree.NodeKey{MachineID: ref.Machine, SessionID: ref.Session})
	if errors.Is(err, sessiontree.ErrNodeNotFound) {
		err = localStatus(http.StatusNotFound)
	}
	return v, err
}

func (b *LocalBackend) Events(_ context.Context, ref proto.EntityRef) ([]proto.SessionTreeEvent, error) {
	return slices.Clone(b.state.Load().Events[ref]), nil
}

func (b *LocalBackend) Worktree(ctx context.Context, node proto.SessionTreeNode) ([]proto.SessionTreeDiffFile, error) {
	if b.hub == nil {
		return nil, nil
	}
	return b.hub.Worktree(ctx, node)
}

func (s *localState) remember(n proto.SessionTreeNode, kind proto.SessionTreeEventKind, report string) {
	ref := n.EntityRef()
	s.Nodes[ref] = n
	if kind == "" {
		return
	}
	const recentLimit = 12
	events := s.Events[ref]
	events = slices.Clone(events[max(0, len(events)-(recentLimit-1)):])
	s.Events[ref] = append(events, proto.SessionTreeEvent{
		EventKey: rand.Text(), Kind: kind, ReportKind: report, RootRef: n.RootEntityRef(),
		ParentRef: n.ParentEntityRef(), NodeRef: ref, CreatedAt: n.UpdatedAt,
	})
}

func (b *LocalBackend) writeNode(ctx context.Context, change func(*localState) (proto.SessionTreeNode, error)) (json.RawMessage, error) {
	var n proto.SessionTreeNode
	err := b.update(ctx, func(s *localState) error {
		var err error
		n, err = change(s)
		return err
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Node proto.SessionTreeNode `json:"node"`
	}{n})
}

func (b *LocalBackend) Root(ctx context.Context, req proto.SessionTreeRootRequest) (json.RawMessage, error) {
	if !validSlotID(req.MachineID) || !validID(req.SessionID) || req.CreateTodo {
		return nil, localStatus(http.StatusBadRequest)
	}
	n, err := sessiontree.ValidateRoot(req, time.Now())
	if err != nil {
		return nil, localStatus(http.StatusBadRequest)
	}
	return b.writeNode(ctx, func(s *localState) (proto.SessionTreeNode, error) {
		if _, exists := s.Nodes[n.EntityRef()]; exists {
			return n, localStatus(http.StatusConflict)
		}
		s.remember(n, "", "")
		return n, nil
	})
}

func setText(target *string, input *string) {
	if input != nil {
		*target = strings.TrimSpace(*input)
	}
}

func (b *LocalBackend) ConfigureNode(ctx context.Context, req proto.SessionTreeConfigRequest) (json.RawMessage, error) {
	ref := proto.SessionTreeResumeRequest{Machine: req.MachineID, Session: req.SessionID}
	return b.changeNode(ctx, ref, "", "", func(_ *localState, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
		if req.Kind != nil {
			n.Kind = cmp.Or(*req.Kind, proto.SessionTreeKindSession)
			if !n.Kind.Valid() {
				return n, localStatus(http.StatusBadRequest)
			}
		}
		if req.Directories != nil {
			dirs, err := sessiontree.NormalizeDirectories(*req.Directories)
			if err != nil {
				return n, localStatus(http.StatusBadRequest)
			}
			n.Directories = dirs
		}
		setText(&n.Title, req.Title)
		setText(&n.Description, req.Description)
		setText(&n.Repo, req.Repo)
		setText(&n.DefaultPool, req.DefaultPool)
		setText(&n.Zone, req.Zone)
		setText(&n.Instructions, req.Instructions)
		setText(&n.TodoID, req.TodoID)
		return n, nil
	})
}

func (b *LocalBackend) SetNodeState(ctx context.Context, req NodeStateUpdate) (json.RawMessage, error) {
	ref := proto.SessionTreeResumeRequest{Machine: req.MachineID, Session: req.SessionID}
	if !req.State.Valid() || req.Hibernated != nil && *req.Hibernated && req.State.Terminal() {
		return nil, localStatus(http.StatusBadRequest)
	}
	return b.changeNode(ctx, ref, proto.SessionTreeEventReport, string(req.State),
		func(_ *localState, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
			updated, err := sessiontree.ApplyRuntimePatch(n, proto.SessionTreeRuntimePatch{
				State: &req.State, Dirty: req.Dirty, ArtifactSummary: req.ArtifactSummary, Hibernated: req.Hibernated,
			}, time.Now())
			if err != nil {
				return n, localStatus(http.StatusConflict)
			}
			return updated, nil
		})
}

func (b *LocalBackend) changeNode(ctx context.Context, ref proto.SessionTreeResumeRequest, kind proto.SessionTreeEventKind,
	report string, change func(*localState, proto.SessionTreeNode) (proto.SessionTreeNode, error)) (json.RawMessage, error) {
	if !validSlotID(ref.Machine) || !validID(ref.Session) {
		return nil, localStatus(http.StatusBadRequest)
	}
	return b.writeNode(ctx, func(s *localState) (proto.SessionTreeNode, error) {
		n, ok := s.Nodes[proto.SessionEntityRef(ref.Machine, ref.Session)]
		if !ok {
			return n, localStatus(http.StatusNotFound)
		}
		n, err := change(s, n)
		if err == nil {
			n.UpdatedAt = time.Now().UTC()
			s.remember(n, kind, report)
		}
		return n, err
	})
}

func (b *LocalBackend) DeleteNode(ctx context.Context, ref proto.SessionTreeResumeRequest) error {
	if !validSlotID(ref.Machine) || !validID(ref.Session) {
		return localStatus(http.StatusBadRequest)
	}
	return b.update(ctx, func(s *localState) error {
		key := proto.SessionEntityRef(ref.Machine, ref.Session)
		if _, ok := s.Nodes[key]; !ok {
			return localStatus(http.StatusNotFound)
		}
		for _, n := range s.Nodes {
			if n.ParentEntityRef() == key {
				return localStatus(http.StatusConflict)
			}
		}
		delete(s.Nodes, key)
		delete(s.Events, key)
		for op, receipt := range s.Launches {
			if receipt.Node == key {
				delete(s.Launches, op)
			}
		}
		return nil
	})
}

func (b *LocalBackend) Approve(ctx context.Context, ref proto.SessionTreeResumeRequest) (json.RawMessage, error) {
	return b.changeNode(ctx, ref, proto.SessionTreeEventReport, "approved",
		func(_ *localState, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
			if n.State != proto.SessionTreeStateInReview {
				return n, localStatus(http.StatusConflict)
			}
			n.State = proto.SessionTreeStateCompleted
			return n, nil
		})
}

func (b *LocalBackend) Resume(ctx context.Context, ref proto.SessionTreeResumeRequest) (json.RawMessage, error) {
	return b.changeNode(ctx, ref, proto.SessionTreeEventResumed, "",
		func(s *localState, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
			return b.resume(ctx, s, n)
		})
}

func (b *LocalBackend) resume(ctx context.Context, s *localState, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	nodes := s.treeNodes()
	if sessiontree.CheckResume(n, n.UpdatedAt) != nil || sessiontree.CheckResumeBudget(sessiontree.FilterNodesByRoot(nodes, n.RootMachineID, n.RootSessionID), n) != nil {
		return n, localStatus(http.StatusConflict)
	}
	if b.hub != nil {
		permission := "plan"
		if n.Policy.AllowWrite {
			permission = "default"
		}
		start := sessionStart{
			Machine: n.MachineID, Cwd: n.Workspace.Path, ResumeID: cmp.Or(n.ResumeHandle, n.SessionID),
			Host: n.Workspace.EngineKind, Permission: permission,
			ClientMsgID: sessiontree.SpawnID(sessiontree.OperationID("cap-resume", string(n.EntityRef()), n.UpdatedAt.Format(time.RFC3339Nano))),
		}
		session, err := b.start(ctx, start)
		if err != nil {
			return n, err
		}
		n.ResumeHandle = session.SessionID
	}
	n.Hibernated, n.HibernatedAt, n.State = false, time.Time{}, proto.SessionTreeStateActive
	return n, nil
}

func (b *LocalBackend) Spawn(ctx context.Context, req proto.SessionTreeSpawnRequest) (json.RawMessage, error) {
	if !validSlotID(req.ParentMachineID) || !validID(req.ParentSessionID) {
		return nil, localStatus(http.StatusBadRequest)
	}
	return b.writeNode(ctx, func(s *localState) (proto.SessionTreeNode, error) {
		return b.spawn(ctx, s, req, proto.SessionTreeNode{})
	})
}

func (b *LocalBackend) Retry(ctx context.Context, ref proto.SessionTreeResumeRequest, pool proto.ExecutionPoolID,
	prompt, key string) (json.RawMessage, error) {
	if !validSlotID(ref.Machine) || !validID(ref.Session) {
		return nil, localStatus(http.StatusBadRequest)
	}
	return b.writeNode(ctx, func(s *localState) (proto.SessionTreeNode, error) {
		n, ok := s.Nodes[proto.SessionEntityRef(ref.Machine, ref.Session)]
		if !ok {
			return n, localStatus(http.StatusNotFound)
		}
		if !retryableNode(proto.SessionTreeView{Node: n}) {
			return n, localStatus(http.StatusConflict)
		}
		if n.Hibernated && pool == "" && prompt == "" {
			resumed, err := b.resume(ctx, s, n)
			if err == nil {
				resumed.RetryCount++
				resumed.UpdatedAt = time.Now().UTC()
				s.remember(resumed, proto.SessionTreeEventResumed, "")
			}
			return resumed, err
		}
		return b.spawn(ctx, s, proto.SessionTreeSpawnRequest{
			IdempotencyKey: key, ParentMachineID: n.ParentMachineID, ParentSessionID: n.ParentSessionID,
			MachineID: n.MachineID, Title: n.Title, Kind: n.Kind, Repo: n.Repo, Zone: n.Zone,
			Description: n.Description, Instructions: n.Instructions, Prompt: cmp.Or(prompt, n.Description),
			DefaultPool: cmp.Or(string(pool), n.DefaultPool), Directories: n.Directories, Policy: &n.Policy,
			Workspace: proto.SessionWorkspaceBinding{
				Mode: n.Workspace.Mode, BaseCWD: n.Workspace.BaseCWD,
				Path: n.Workspace.Path, EngineKind: n.Workspace.EngineKind, Branch: n.Workspace.Branch,
			},
		}, n)
	})
}

func (b *LocalBackend) spawn(ctx context.Context, s *localState, req proto.SessionTreeSpawnRequest, predecessor proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	var n proto.SessionTreeNode
	if req.CreateTodo || req.MachineID != "" && !validSlotID(req.MachineID) ||
		req.SessionID != "" && !validID(req.SessionID) || len(req.IdempotencyKey) > 256 {
		return n, localStatus(http.StatusBadRequest)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return n, err
	}
	fingerprint := sessiontree.OperationID(string(raw))
	parentRef := proto.SessionEntityRef(req.ParentMachineID, req.ParentSessionID)
	key := cmp.Or(strings.TrimSpace(req.IdempotencyKey), req.SessionID, rand.Text())
	op := sessiontree.SpawnID(sessiontree.OperationID("cap-spawn", string(parentRef), string(predecessor.EntityRef()), key))
	if receipt, exists := s.Launches[op]; exists {
		if receipt.Request != fingerprint {
			return n, localStatus(http.StatusConflict)
		}
		return s.Nodes[receipt.Node], nil
	}

	parent, hasParent := s.Nodes[parentRef]
	retry := predecessor.SessionID != ""
	if !hasParent && (!retry || predecessor.ParentEntityRef() != "") {
		return n, localStatus(http.StatusNotFound)
	}
	req.MachineID = cmp.Or(req.MachineID, parent.MachineID)
	req.SessionID = cmp.Or(req.SessionID, op)
	nodes := s.treeNodes()
	if hasParent {
		nodes = sessiontree.FilterNodesByRoot(nodes, parent.RootMachineID, parent.RootSessionID)
	}
	poolID := sessiontree.ResolveEffectivePool(nodes, sessiontree.KeyOf(parent), cmp.Or(req.DefaultPool, req.Pool))
	if poolID == "" {
		poolID = predecessor.DefaultPool
	}
	req.DefaultPool = poolID
	candidate, err := s.target(&req, parent, b.hub != nil)
	if err != nil {
		return n, err
	}
	now := time.Now().UTC()
	if hasParent {
		n, err = sessiontree.ValidateSpawn(nodes, req, now)
	} else {
		n, err = sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
			MachineID: req.MachineID, SessionID: req.SessionID, Kind: req.Kind, Title: req.Title, Repo: req.Repo,
			Description: req.Description, Instructions: req.Instructions, Directories: req.Directories,
			Zone: req.Zone, DefaultPool: req.DefaultPool, Workspace: req.Workspace, Policy: req.Policy,
		}, now)
	}
	if err != nil {
		switch {
		case errors.Is(err, sessiontree.ErrConcurrencyExceeded), errors.Is(err, sessiontree.ErrDuplicateNode),
			errors.Is(err, sessiontree.ErrParentTerminal):
			return n, localStatus(http.StatusConflict)
		default:
			return n, localStatus(http.StatusBadRequest)
		}
	}
	if _, exists := s.Nodes[n.EntityRef()]; exists {
		return n, localStatus(http.StatusConflict)
	}

	if b.hub != nil {
		if err := b.launchChild(ctx, &n, req, candidate, op); err != nil {
			return n, err
		}
	}
	if retry {
		n.PredecessorRef, n.RetryCount = predecessor.EntityRef(), predecessor.RetryCount+1
		predecessor.SuccessorRef, predecessor.UpdatedAt = n.EntityRef(), now
		s.remember(predecessor, "", "")
	}
	s.remember(n, proto.SessionTreeEventSpawned, "")
	s.Launches[op] = launchReceipt{Request: fingerprint, Node: n.EntityRef()}
	return n, nil
}

func (s *localState) target(req *proto.SessionTreeSpawnRequest, parent proto.SessionTreeNode, dispatch bool) (proto.ExecutionPoolCandidate, error) {
	var candidate proto.ExecutionPoolCandidate
	if req.DefaultPool == "" {
		return candidate, nil
	}
	id := proto.ExecutionPoolID(req.DefaultPool)
	p, ok := s.Pools[id]
	if !ok || p.Kind != proto.ExecutionPoolNode {
		return candidate, localStatus(http.StatusBadRequest)
	}
	if len(p.Machines) > 0 {
		if req.MachineID == parent.MachineID && !slices.Contains(p.Machines, req.MachineID) &&
			req.Workspace.Path == "" && req.Workspace.BaseCWD == "" {
			req.MachineID = p.Machines[0]
		}
		if !slices.Contains(p.Machines, req.MachineID) {
			return candidate, localStatus(http.StatusBadRequest)
		}
	} else if p.MemberMode == proto.PoolMembersExplicit {
		return candidate, localStatus(http.StatusConflict)
	}
	if p.MaxConcurrentTasks > 0 {
		count := 0
		for _, n := range s.Nodes {
			if !n.State.Terminal() && !n.Hibernated && n.DefaultPool == req.DefaultPool {
				count++
			}
		}
		if count >= p.MaxConcurrentTasks {
			return candidate, localStatus(http.StatusConflict)
		}
	}
	if dispatch && req.MachineID != parent.MachineID && req.Workspace.Path == "" && req.Workspace.BaseCWD == "" {
		local := proto.SessionTreeNode{Directories: req.Directories}
		req.Workspace.Path = cmp.Or(local.MachineDirs()[req.MachineID], parent.MachineDirs()[req.MachineID])
		if req.Workspace.Path == "" && parent.MachineID != "" {
			return candidate, localStatus(http.StatusBadRequest)
		}
	}
	if len(p.Candidates) > 0 {
		return p.Candidates[0], nil
	}
	return proto.ExecutionPoolCandidate{Spec: p.Spec, Launcher: p.Launcher, Speed: p.Speed, PermissionMode: p.PermissionMode}, nil
}

func (b *LocalBackend) launchChild(ctx context.Context, n *proto.SessionTreeNode, req proto.SessionTreeSpawnRequest,
	candidate proto.ExecutionPoolCandidate, op string) error {
	if req.ParentMachineID != "" && n.MachineID != req.ParentMachineID &&
		req.Workspace.Path == "" && req.Workspace.BaseCWD == "" {
		return localStatus(http.StatusBadRequest)
	}
	start := sessionStart{
		Machine: n.MachineID, Cwd: cmp.Or(n.Workspace.Path, n.Workspace.BaseCWD),
		Launcher: cmp.Or(req.Launcher, candidate.Launcher), Runtime: candidate.Spec.Runtime, Channel: candidate.Spec.Channel,
		Model: candidate.Spec.Model, Effort: candidate.Spec.Effort, Speed: candidate.Speed,
		Permission: "plan", ClientMsgID: op, Host: n.Workspace.EngineKind, TabName: n.Title,
		Prompt: sessiontree.BuildBrief(req.Prompt, req.Instructions),
	}
	if n.ParentSessionID != "" {
		start.ParentMachine, start.ParentSession, start.SubagentOrigin = n.ParentMachineID, n.ParentSessionID, proto.SubagentOriginSpawned
	}
	if n.Policy.AllowWrite {
		start.Permission = "default"
	}
	if req.CreateWorktree || n.Depth > 0 && n.Policy.AllowWrite && n.Workspace.Path == "" {
		if n.Workspace.Mode != proto.WorkspaceModeIsolatedWorktree || start.Cwd == "" {
			return localStatus(http.StatusBadRequest)
		}
		var checkout proto.WorktreeAdded
		if err := b.hub.call(ctx, http.MethodPost, machinePath(n.MachineID)+"/worktree/add", nil,
			map[string]string{"cwd": start.Cwd, "kind": start.Host, "name_hint": n.Title}, &checkout); err != nil {
			return err
		}
		if checkout.Path == "" {
			return errors.New("Hub did not return a worktree path")
		}
		n.Workspace.BaseCWD, n.Workspace.Path, n.Workspace.Branch = start.Cwd, checkout.Path, checkout.Branch
		start.Cwd, start.WorkspaceID = checkout.Path, checkout.WorkspaceID
	} else if n.Depth > 0 && n.Policy.AllowWrite {
		var checkout proto.WorktreeStatus
		if err := b.hub.call(ctx, http.MethodPost, machinePath(n.MachineID)+"/worktree/status", nil,
			map[string]string{"cwd": start.Cwd, "kind": start.Host}, &checkout); err != nil {
			return err
		}
		if !checkout.Worktree || !checkout.Ours {
			return localStatus(http.StatusConflict)
		}
	}

	row, err := b.start(ctx, start)
	if err != nil {
		return err
	}
	if row.SessionID != n.SessionID && n.Depth == 0 {
		n.RootSessionID = row.SessionID
	}
	n.SessionID = row.SessionID
	n.Workspace.Path = cmp.Or(row.Cwd, n.Workspace.Path)
	return nil
}

func machinePath(id string) string { return "/api/v1/machines/" + url.PathEscape(id) }

func (b *LocalBackend) start(ctx context.Context, start sessionStart) (proto.Session, error) {
	var out struct {
		Session proto.Session `json:"session"`
	}
	if err := b.hub.call(ctx, http.MethodPost, sessionsPath, nil, start, &out); err != nil {
		return out.Session, err
	}
	if !validID(out.Session.SessionID) || out.Session.MachineID != "" && out.Session.MachineID != start.Machine {
		return out.Session, fmt.Errorf("Hub did not return a session for the requested computer")
	}
	if out.Session.Status == proto.StatusBlocked {
		return out.Session, localStatus(http.StatusConflict)
	}
	return out.Session, nil
}
