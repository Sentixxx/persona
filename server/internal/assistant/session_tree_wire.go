package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/hierarchy"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/observeddiscovery"
	"github.com/nwverse/persona/server/internal/assistant/references"
	"github.com/nwverse/persona/server/internal/assistant/treehandover"
	"github.com/nwverse/persona/server/internal/assistant/treehibernate"
	"github.com/nwverse/persona/server/internal/assistant/treeretry"
	"github.com/nwverse/persona/server/internal/assistant/worktreediff"
	"github.com/nwverse/persona/server/internal/nodegraph"
)

const codeSessionReferenceDenied = references.CodeSessionReferenceDenied

type sessionTreeBundle struct {
	hierarchy         *hierarchy.Component
	references        *references.Component
	worktreeDiff      *worktreediff.Component
	treeRetry         *treeretry.Component
	treeHibernate     *treehibernate.Component
	treeHandover      *treehandover.Component
	observedDiscovery *observeddiscovery.Component
}

func newSessionTreeBundle(s *Service, g nodegraph.Port) *sessionTreeBundle {
	h := treeHost{Service: s, graph: g}
	return &sessionTreeBundle{
		hierarchy:         hierarchy.New(h),
		references:        references.New(h),
		worktreeDiff:      worktreediff.New(h),
		treeRetry:         treeretry.New(h),
		treeHibernate:     treehibernate.New(h),
		treeHandover:      treehandover.New(h),
		observedDiscovery: observeddiscovery.New(h),
	}
}

func (s *Service) initTreeComponents(g nodegraph.Port) *sessionTreeBundle {
	tb := newSessionTreeBundle(s, g)
	s.treeComps.Store(tb)
	return tb
}

func (s *Service) registerTreeModules(reg *seam.Registry) {
	tb := s.tree()
	reg.Register(hierarchy.NewModule(tb.hierarchy))
	reg.Register(references.NewModule(tb.references))
	reg.Register(treeretry.NewModule(tb.treeRetry))
	reg.Register(worktreediff.NewModule(tb.worktreeDiff))
	reg.Register(treehibernate.NewModule(tb.treeHibernate))
	reg.Register(treehandover.NewModule(tb.treeHandover))
	reg.Register(observeddiscovery.NewModule(tb.observedDiscovery))
}

func (s *Service) tree() *sessionTreeBundle {
	if tb := s.treeComps.Load(); tb != nil {
		return tb
	}
	var g nodegraph.Port
	if pr := s.projectsComp.Load(); pr != nil {
		g = pr.Graph()
	} else {
		g = s.newNodeGraph()
	}
	tb := newSessionTreeBundle(s, g)
	if s.treeComps.CompareAndSwap(nil, tb) {
		if sink, ok := g.(nodegraph.HookSink); ok {
			reg := seam.NewRegistry(noopRoutes{}, seamAccess{}, seamBodies{}, seamDefects{s})
			s.registerTreeModules(reg)
			reg.Seal()
			reg.BindGraph(sink)
		}
		return tb
	}
	return s.treeComps.Load()
}

func (s *Service) hierarchy() *hierarchy.Component                 { return s.tree().hierarchy }
func (s *Service) references() *references.Component               { return s.tree().references }
func (s *Service) worktreeDiff() *worktreediff.Component           { return s.tree().worktreeDiff }
func (s *Service) treeRetry() *treeretry.Component                 { return s.tree().treeRetry }
func (s *Service) treeHibernate() *treehibernate.Component         { return s.tree().treeHibernate }
func (s *Service) treeHandover() *treehandover.Component           { return s.tree().treeHandover }
func (s *Service) observedDiscovery() *observeddiscovery.Component { return s.tree().observedDiscovery }

type treeHost struct {
	*Service
	graph nodegraph.Port
}

func (h treeHost) Graph() nodegraph.Port {
	if h.graph != nil {
		return h.graph
	}
	return h.nodeGraph()
}
func (h treeHost) HasRuntime() bool { return h.hub != nil || h.devs != nil }
