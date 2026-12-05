package projects

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// Test hooks used solely by integration tests that still construct a full assistant.Service
// in package assistant. Production code never calls these (checked by
// TestComponentTestHooksAreNotCalledInProduction in internal/archguard).

const (
	TestHookProjectImportMarker       = projectImportMarker
	TestHookSessionRoutingKey         = sessionRoutingKey
	TestHookSessionRoutingRoute       = sessionRoutingRoute
	TestHookSessionRoutingSessRoute   = sessionRoutingSessRoute
	TestHookSessionRoutingTriagePath  = sessionRoutingTriagePath
	TestHookSessionRoutingMastersPath = sessionRoutingMastersPath
	TestHookTreeRoutingSettingsKey    = treeRoutingSettingsKey
)

type (
	TestHookProjectEvent struct {
		assignment assistantwire.ProjectAssignment
		from       assistantwire.ProjectID
		actor      string
		superseded *assistantwire.ProjectAssignment
	}
	TestHookProjectSortPass        = projectSortPass
	TestHookProjectSortModel       = projectSortModel
	TestHookProjectModelCandidate  = projectModelCandidate
	TestHookProjectModelCorrection = projectModelCorrection
	TestHookProjectModelInput      = projectModelInput
	TestHookProjectModelText       = projectModelText
	TestHookRoutedLeaderSummary    = routedLeaderSummary
	TestHookRoutedProjectView      = routedProjectView
)

func (e TestHookProjectEvent) TestHookFields() (assistantwire.ProjectAssignment, assistantwire.ProjectID, string, *assistantwire.ProjectAssignment) {
	return e.assignment, e.from, e.actor, e.superseded
}

func (c *Component) TestHookBookEvents() []TestHookProjectEvent {
	c.projects.mu.Lock()
	defer c.projects.mu.Unlock()
	out := make([]TestHookProjectEvent, len(c.projects.events))
	for i, ev := range c.projects.events {
		out[i] = TestHookProjectEvent{
			assignment: ev.assignment,
			from:       ev.from,
			actor:      ev.actor,
			superseded: ev.superseded,
		}
	}
	return out
}

func (c *Component) TestHookBookAssignments() map[[2]string]assistantwire.ProjectAssignment {
	c.projects.mu.Lock()
	defer c.projects.mu.Unlock()
	return maps.Clone(c.projects.assignments)
}

func (c *Component) TestHookBookImports(marker string) (map[string]string, bool) {
	c.projects.mu.Lock()
	defer c.projects.mu.Unlock()
	m, ok := c.projects.imports[marker]
	return maps.Clone(m), ok
}

func (c *Component) TestHookBookImportedAt(marker string) time.Time {
	c.projects.mu.Lock()
	defer c.projects.mu.Unlock()
	return c.projects.importedAt[marker]
}

func (c *Component) TestHookLockBook() func() {
	c.projects.mu.Lock()
	return c.projects.mu.Unlock
}

func (c *Component) TestHookTryLockRoutingWrite() bool {
	if c.routing.writeMu.TryLock() {
		c.routing.writeMu.Unlock()
		return true
	}
	return false
}

func (c *Component) TestHookSortingRunning() bool {
	c.sorting.mu.Lock()
	defer c.sorting.mu.Unlock()
	return c.sorting.running
}

func (c *Component) TestHookSetSortingRunning(running bool) bool {
	c.sorting.mu.Lock()
	defer c.sorting.mu.Unlock()
	rescan := c.sorting.rescan
	c.sorting.running = running
	return rescan
}

func (c *Component) TestHookSeedRoutingCache(cfg SessionRoutingConfig) {
	c.routing.mu.Lock()
	defer c.routing.mu.Unlock()
	c.routing.loaded = true
	c.routing.stored = cfg
}

func (c *Component) TestHookProjectRoutingView(ctx context.Context, cfg SessionRoutingConfig) (SessionRoutingConfig, []SessionRouteRule) {
	return c.projectRoutingView(ctx, cfg)
}

func (c *Component) TestHookProjectRulePass(ctx context.Context, store ProjectStore) (TestHookProjectSortPass, error) {
	return c.projectRulePass(ctx, store)
}

func (c *Component) TestHookSortProjectBatch(ctx context.Context, subjects map[ProjectSortKey]proto.Session, projs, rules bool) error {
	return c.sortProjectBatch(ctx, subjects, projs, rules)
}

func (c *Component) TestHookSortAllProjects(ctx context.Context, dryRun bool) (assistantwire.ProjectSortResult, error) {
	return c.sortAllProjects(ctx, dryRun)
}

func (c *Component) TestHookUnsortedProjects(ctx context.Context, kind string, cursor [2]string, limit int) ([]assistantwire.ProjectAssignment, error) {
	return c.unsortedProjects(ctx, kind, cursor, limit)
}

func (c *Component) TestHookEffectiveSessionProjects(ctx context.Context, store ProjectStore, keys []sessiontree.NodeKey, nodes []proto.SessionTreeNode, live []proto.Session, override *assistantwire.ProjectAssignment) (map[sessiontree.NodeKey]assistantwire.ProjectEffective, error) {
	return c.effectiveSessionProjects(ctx, store, keys, nodes, live, override)
}

func (c *Component) TestHookLoadSessionProjectRoutes(ctx context.Context, snap *SessionRoutingSnapshot, sessions []proto.Session, complete bool) {
	c.loadSessionProjectRoutes(ctx, snap, sessions, complete)
}

func (c *Component) TestHookRecordProjectSessions(ctx context.Context, store ProjectStore, live map[ProjectSortKey]proto.Session, keys []ProjectSortKey) error {
	return c.recordProjectSessions(ctx, store, live, keys)
}

func (c *Component) TestHookAssistantOwnSession(ctx context.Context, id string) bool {
	return c.assistantOwnSession(ctx, id)
}

func (c *Component) TestHookPutSessionTriageClassification(ctx context.Context, rec SessionTriageClassification) error {
	return c.putSessionTriageClassification(ctx, rec)
}

func (c *Component) TestHookSessionRoutingTriageModel(ctx context.Context) JSONModel {
	return c.sessionRoutingTriageModel(ctx)
}

func TestHookSetSnapshotFilings(snap *SessionRoutingSnapshot, filings map[[2]string]DirectionFilingView) {
	snap.filings = filings
}

func TestHookUseProjectModel(p *TestHookProjectSortPass, budget int, call func(context.Context) TestHookProjectSortModel) {
	settings := defaultProjectModelSortSettings()
	settings.HourlyCallBudget = budget
	p.useProjectModel(settings, call)
}

func TestHookSortRecord(ctx context.Context, p *TestHookProjectSortPass, subject db.ProjectSubject, attrs assistantwire.ProjectRuleAttributes, complete bool, sender, preview string) error {
	return p.sort(ctx, projectAttributeRecord{
		subject:  subject,
		attrs:    attrs,
		complete: complete,
		sender:   sender,
		preview:  preview,
	})
}

func TestHookSortSubject(ctx context.Context, p *TestHookProjectSortPass, subject db.ProjectSubject) (bool, error) {
	record, err := p.service.projectAttributes(ctx, p.store, subject)
	if err != nil || record == nil {
		return false, err
	}
	return true, p.sort(ctx, *record)
}

func TestHookFlushModelInbox(ctx context.Context, p *TestHookProjectSortPass) error {
	return p.flushModelInbox(ctx)
}

func TestHookAskProjectModel(ctx context.Context, model TestHookProjectSortModel, lang string, input TestHookProjectModelInput) (int, error) {
	res, err := askProjectModel(ctx, model, lang, input)
	return len(res), err
}

func TestHookCleanSessionRoutingConfig(in SessionRoutingConfig) (SessionRoutingConfig, error) {
	return cleanSessionRoutingConfig(in)
}

func TestHookClassifySessionRoutingDetailed(
	ctx context.Context,
	m JSONModel,
	lang, extraRules, poolUsed, modelUsed, machine string,
	sess proto.Session,
	preAssigned string,
	masters []TestHookRoutedLeaderSummary,
	now time.Time,
) (SessionTriageClassification, error) {
	return classifySessionRoutingDetailed(ctx, m, lang, extraRules, poolUsed, modelUsed, machine, sess, preAssigned, slices.Clone(masters), now)
}
