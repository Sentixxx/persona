package references

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// Store is the persistence subset for session-tree reference allowlists and user @-mention grants.
type Store interface {
	SessionTreeReferenceRules(context.Context, sessiontree.NodeKey, ...string) ([]proto.SessionTreeNode, []sessiontree.NodeKey, []sessiontree.NodeKey, error)
	SessionTreeSetReferenceAllowlist(context.Context, sessiontree.NodeKey, sessiontree.NodeKey, []sessiontree.NodeKey) (sessiontree.ReferenceDecision, error)
	SessionTreeRecordUserReferences(context.Context, sessiontree.NodeKey, string, []sessiontree.NodeKey) error
}

// Host is what the references component takes from the assistant Service: platform.Base,
// the shared L0 nodegraph, caller/language context, machine alias resolution, and question recheck.
type Host interface {
	platform.Base

	Graph() nodegraph.Port

	ToolLanguage(ctx context.Context) string
	ToolCaller(ctx context.Context) (machine, conversation string)
	IsAgentToolSurface(ctx context.Context) bool

	Canonical(machine string) string
	ReferenceMachine(machine string) string
	PhysicalAliases(machine string) []string
	ResolvePhysicalMachine(machine string) (string, []string)
	NodeSession(machine, id string) (proto.Session, bool)
	IsProjectLeader(ctx context.Context, machine, session string) bool
	ResolveA2ARef(ctx context.Context, machine, session string) (outMachine, outSession string)
	RecheckRoutedQuestions(ctx context.Context, now time.Time)
}

// Component owns session-tree reference governance, allowlist routes, and tree_allow_siblings.
type Component struct {
	host         Host
	fallbackOnce sync.Once
	fallback     *nodegraph.MemGraph
}

// New constructs a references Component backed by host. A nil host is a defect.
func New(host Host) *Component {
	if host == nil {
		defect.Raise("references.New", "the host is nil")
	}
	c := &Component{host: host}
	if sink, ok := host.Graph().(nodegraph.HookSink); ok && sink != nil {
		sink.RegisterPolicyHook(referencesPolicyHook{comp: c})
	}
	return c
}

// Module registers the reference HTTP route, tree_allow_siblings tool, and graph hooks through kernel/seam.
type Module struct {
	comp *Component
}

// NewModule wraps comp as a seam.Module. A nil comp is a defect.
func NewModule(comp *Component) Module {
	if comp == nil {
		defect.Raise("references.NewModule", "the component is nil")
	}
	return Module{comp: comp}
}

// Name is the references module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("references") }

// Register adds the reference route, tree_allow_siblings tool, GraphSubscriber, and PolicyHook through k.
func (m Module) Register(k seam.Kernel) {
	if m.comp == nil {
		defect.Raise("references.Module.Register", "a Module comes from NewModule")
	}
	m.comp.registerRoutes(k)
	k.Tool(seam.NewTool("tree_allow_siblings", m.comp.seamToolTreeAllowSiblings))
	k.GraphSubscriber(referencesGraphSubscriber{comp: m.comp})
	k.PolicyHook(referencesPolicyHook{comp: m.comp})
}

// BindGraphHooks installs the component's GraphSubscriber and PolicyHook directly on sink.
func (c *Component) BindGraphHooks(sink nodegraph.HookSink) {
	if sink == nil {
		return
	}
	sink.RegisterSubscriber(referencesGraphSubscriber{comp: c})
	sink.RegisterPolicyHook(referencesPolicyHook{comp: c})
}

func (c *Component) nodeGraph() nodegraph.Port {
	if g := c.host.Graph(); g != nil {
		return g
	}
	c.fallbackOnce.Do(func() {
		c.fallback = nodegraph.NewMemGraph()
		c.fallback.RegisterPolicyHook(referencesPolicyHook{comp: c})
	})
	return c.fallback
}

func (c *Component) refStore() Store {
	if st, ok := c.host.Store().(Store); ok && st != nil {
		return st
	}
	return nil
}
