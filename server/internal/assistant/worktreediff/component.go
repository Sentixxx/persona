package worktreediff

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// Host is the narrow capability set worktreediff takes from the assistant Service.
type Host interface {
	platform.Base

	Graph() nodegraph.Port

	LiveSession(ctx context.Context, machine, sid string) (proto.Session, bool)
	LatestTurnError(sess proto.Session) (errText, errKind, errCode string)
	WithLifecycle(fn func() error) error
	BroadcastChanged(ctx context.Context)
}

// Component computes read-only git diff summaries for isolated worktree nodes and decorates graph queries.
type Component struct {
	host  Host
	mu    sync.Mutex
	diffs map[nodegraphwire.NodeID]proto.SessionTreeDiffSummary
}

// New constructs a worktreediff Component backed by host. A nil host is a defect.
func New(host Host) *Component {
	if host == nil {
		defect.Raise("worktreediff.New", "the host is nil")
	}
	return &Component{host: host}
}

// Module registers worktreediff's GraphSubscriber and NodeDecorator through kernel/seam.
type Module struct {
	comp *Component
}

// NewModule wraps comp as a seam.Module. A nil comp is a defect.
func NewModule(comp *Component) Module {
	if comp == nil {
		defect.Raise("worktreediff.NewModule", "the component is nil")
	}
	return Module{comp: comp}
}

// Name is the worktreediff module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("worktreediff") }

// Register adds the GraphSubscriber and NodeDecorator through k.
func (m Module) Register(k seam.Kernel) {
	if m.comp == nil {
		defect.Raise("worktreediff.Module.Register", "a Module comes from NewModule")
	}
	k.GraphSubscriber(diffSubscriber{comp: m.comp})
	k.NodeDecorator(diffDecorator{comp: m.comp})
}

// Compute queries read-only git.status and git.diff on node's machine and summarizes uncommitted changes.
func (c *Component) Compute(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeDiffSummary, error) {
	if node.Workspace.Mode != proto.WorkspaceModeIsolatedWorktree {
		return proto.SessionTreeDiffSummary{}, nil
	}
	cwd := strings.TrimSpace(node.Workspace.Path)
	if cwd == "" {
		return proto.SessionTreeDiffSummary{}, errors.New("isolated worktree path is empty")
	}
	gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	var status struct {
		IsRepo bool `json:"is_repo"`
		Files  []struct {
			Path     string `json:"path"`
			Index    string `json:"index"`
			Worktree string `json:"worktree"`
			Added    int    `json:"added"`
			Deleted  int    `json:"deleted"`
			Binary   bool   `json:"binary"`
		} `json:"files"`
	}
	if err := c.host.Call(gctx, node.MachineID, "git.status", map[string]any{"cwd": cwd}, &status); err != nil {
		return proto.SessionTreeDiffSummary{}, err
	}
	var summary proto.SessionTreeDiffSummary
	if !status.IsRepo {
		summary = proto.SessionTreeDiffSummary{Summary: "clean (0 files changed)"}
	} else {
		files := make([]proto.SessionTreeDiffFile, 0, len(status.Files))
		for _, f := range status.Files {
			if f.Index == "?" && f.Worktree == "?" && f.Added == 0 && !f.Binary {
				var diff struct {
					Text      string `json:"diff"`
					Truncated bool   `json:"truncated"`
				}
				if err := c.host.Call(gctx, node.MachineID, "git.diff", map[string]any{"cwd": cwd, "path": f.Path}, &diff); err == nil && !diff.Truncated {
					f.Added, f.Binary = sessiontree.UntrackedDiffStats(diff.Text)
				}
			}
			files = append(files, proto.SessionTreeDiffFile{
				Path:     f.Path,
				Index:    f.Index,
				Worktree: f.Worktree,
				Added:    f.Added,
				Deleted:  f.Deleted,
				Binary:   f.Binary,
			})
		}
		summary = sessiontree.SummarizeDiffFiles(files)
	}
	id := nodegraphwire.SessionNodeID(node.MachineID, node.SessionID)
	c.mu.Lock()
	if c.diffs == nil {
		c.diffs = make(map[nodegraphwire.NodeID]proto.SessionTreeDiffSummary)
	}
	c.diffs[id] = summary
	c.mu.Unlock()
	return summary, nil
}

// ObserveTurnSettled computes uncommitted worktree diff stats on error-free settled turns
// and transitions non-project session nodes out of "active" according to their settled outcome.
func (c *Component) ObserveTurnSettled(ctx context.Context, machine, sid string) {
	g := c.host.Graph()
	if g == nil {
		return
	}
	gn, err := g.GetNode(ctx, nodegraphwire.SessionNodeID(machine, sid))
	if err != nil || gn == nil {
		return
	}
	node, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !ok || node.Kind == proto.SessionTreeKindProject || node.State.Terminal() || node.Hibernated || node.Hibernating {
		return
	}
	sess, live := c.host.LiveSession(ctx, machine, sid)
	if !live {
		if node.Observed {
			isRoot := gn.Labels["role"] == "project_root"
			if uerr := c.host.WithLifecycle(func() error {
				cur, gerr := g.GetNode(ctx, gn.ID)
				if gerr != nil || cur == nil {
					return gerr
				}
				latest, ok := nodegraph.SessionTreeNodeFromGraphNode(*cur)
				if !ok || latest.State.Terminal() {
					return nil
				}
				latest.State = proto.SessionTreeStateCompleted
				latest.UpdatedAt = time.Now().UTC()
				_, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(latest, isRoot))
				return err
			}); uerr == nil {
				c.host.BroadcastChanged(ctx)
			}
		}
		return
	}
	if sess.Status == proto.StatusWorking || sess.Starting {
		return
	}
	turnErr, turnKind, turnCode := c.host.LatestTurnError(sess)
	if strings.TrimSpace(turnErr) != "" || strings.TrimSpace(turnKind) != "" || strings.TrimSpace(turnCode) != "" {
		return
	}
	var diff proto.SessionTreeDiffSummary
	hasDiff := false
	if !node.Observed && node.Depth > 0 && node.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree && strings.TrimSpace(node.Workspace.Path) != "" {
		computed, derr := c.Compute(ctx, node)
		if derr != nil {
			return
		}
		diff = computed
		hasDiff = true
	}
	isRoot := gn.Labels["role"] == "project_root"
	changed := false
	err = c.host.WithLifecycle(func() error {
		cur, gerr := g.GetNode(ctx, gn.ID)
		if gerr != nil || cur == nil {
			return gerr
		}
		latest, ok := nodegraph.SessionTreeNodeFromGraphNode(*cur)
		if !ok || latest.State.Terminal() {
			return nil
		}
		nextState := latest.State
		if hasDiff {
			latest.Workspace.Dirty = diff.Dirty
			latest.ArtifactSummary = sessiontree.FormatArtifactSummaryWithDiff(latest.ArtifactSummary, diff)
			changed = true
		}
		rawSt := strings.ToLower(strings.TrimSpace(sess.State))
		switch {
		case hasDiff && diff.Dirty:
			nextState = proto.SessionTreeStateInReview
		case sess.PendingInteractions > 0 || sess.AwaitsReply || rawSt == "needs_you" || rawSt == "waiting_approval":
			nextState = proto.SessionTreeStateNeedsYou
		case sess.Status == proto.StatusDone || sess.Status == proto.StatusOffline:
			nextState = proto.SessionTreeStateCompleted
		case latest.State == proto.SessionTreeStateInReview && !latest.Workspace.Dirty && latest.Workspace.Mode == proto.WorkspaceModeSharedRO:
			nextState = proto.SessionTreeStateWaiting
		case latest.State == proto.SessionTreeStateActive || latest.State == proto.SessionTreeStateRetrying || latest.State == proto.SessionTreeStateNeedsYou:
			nextState = proto.SessionTreeStateWaiting
		}
		if nextState != latest.State {
			latest.State = nextState
			changed = true
		}
		if !changed {
			return nil
		}
		latest.UpdatedAt = time.Now().UTC()
		_, uerr := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(latest, isRoot))
		return uerr
	})
	if err == nil && changed {
		c.host.BroadcastChanged(ctx)
	}
}

type diffSubscriber struct {
	comp *Component
}

func (diffSubscriber) Name() string { return "worktreediff" }

func (s diffSubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	if ev.Kind == nodegraphwire.TurnSettled && ev.NodeID.Kind == nodegraphwire.KindSession {
		s.comp.ObserveTurnSettled(ctx, string(ev.NodeID.Scope), string(ev.NodeID.Entity))
	}
}

type diffDecorator struct {
	comp *Component
}

func (diffDecorator) Key() string { return "worktree_diff" }

func (d diffDecorator) DecorateNodes(_ context.Context, ids []nodegraphwire.NodeID) (map[nodegraphwire.NodeID]json.RawMessage, error) {
	d.comp.mu.Lock()
	defer d.comp.mu.Unlock()
	if len(d.comp.diffs) == 0 {
		return nil, nil
	}
	var out map[nodegraphwire.NodeID]json.RawMessage
	for _, id := range ids {
		if diff, ok := d.comp.diffs[id]; ok {
			if out == nil {
				out = make(map[nodegraphwire.NodeID]json.RawMessage)
			}
			raw, _ := json.Marshal(diff)
			out[id] = raw
		}
	}
	return out, nil
}
