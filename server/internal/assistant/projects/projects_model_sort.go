package projects

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	projectModelBatchSize       = 20
	projectModelMaxFolders      = 32
	projectModelDefaultBudget   = 300
	projectModelMaxBudget       = 5000
	projectModelFallbackReserve = 60
	projectModelTimeout         = 30 * time.Second
	projectModelFallbackTimeout = 6 * time.Second
)

type projectModelSortSettings struct {
	SuggestThreshold float64 `json:"suggest_threshold"`
	AssignThreshold  float64 `json:"assign_threshold"`
	HourlyCallBudget int     `json:"hourly_call_budget"`
}

func defaultProjectModelSortSettings() projectModelSortSettings {
	return projectModelSortSettings{SuggestThreshold: 0.45, AssignThreshold: 0.78, HourlyCallBudget: projectModelDefaultBudget}
}

func (c projectModelSortSettings) valid() bool {
	_, err := projectadapt.ModelThresholds(c.SuggestThreshold, c.AssignThreshold)
	return err == nil && c.HourlyCallBudget >= 0 && c.HourlyCallBudget <= projectModelMaxBudget
}

type projectSortModel interface {
	Complete(context.Context, string, string, int) (string, error)
}

type projectModelPass struct {
	call          func(context.Context) projectSortModel
	thresholds    project.ModelThresholds
	budget        int
	catalog       string
	revision      string
	input         projectModelInput
	primed        bool
	batchSessions bool
	sessions      []projectModelSubject
	inbox         []projectModelSubject
	first         map[string]string
}

type projectModelCandidate struct {
	ProjectID   assistantwire.ProjectID `json:"project_id"`
	Name        string                  `json:"name"`
	Aliases     []string                `json:"aliases,omitempty"`
	Description string                  `json:"description,omitempty"`
	Scope       string                  `json:"scope,omitempty"`
	// Folders keep each directory's machine so the model never generalizes a
	// folder from one machine to another.
	Folders []projectModelFolder `json:"folders,omitempty"`
}

type projectModelFolder struct {
	MachineID string `json:"machine_id"`
	Pattern   string `json:"pattern"`
}

type projectModelText struct {
	Kind        string   `json:"kind"`
	MachineID   string   `json:"machine_id,omitempty"`
	Title       string   `json:"title,omitempty"`
	Notes       string   `json:"notes,omitempty"`
	FirstPrompt string   `json:"first_user_prompt,omitempty"`
	CWD         string   `json:"cwd,omitempty"`
	Repos       []string `json:"repositories,omitempty"`
	Branch      string   `json:"branch,omitempty"`
	Summary     string   `json:"summary,omitempty"`
	Source      string   `json:"source,omitempty"`
	Sender      string   `json:"sender,omitempty"`
	Preview     string   `json:"preview,omitempty"`
}

type projectModelCorrection struct {
	Item      projectModelText        `json:"item"`
	ProjectID assistantwire.ProjectID `json:"project_id"`
}

type projectModelInput struct {
	Projects    []projectModelCandidate  `json:"projects"`
	Corrections []projectModelCorrection `json:"owner_corrections,omitempty"`
	Items       []projectModelText       `json:"items"`
}

type projectModelSubject struct {
	record  projectAttributeRecord
	old     assistantwire.ProjectAssignment
	text    projectModelText
	version string
}

func (p *projectSortPass) configureModel(ctx context.Context) {
	c := p.service
	if !c.host.HasHub() {
		return
	}
	cfg := c.sessionRoutingConfig(ctx)
	settings := cmp.Or(cfg.ProjectModelSort, new(defaultProjectModelSortSettings()))
	if !settings.valid() || settings.HourlyCallBudget == 0 {
		return
	}
	pool := cfg.TriagePoolID
	if pool == "" {
		binding, err := c.host.ResolveModel(ctx, "agent.triage")
		if err != nil || !c.host.ModelUsable(ctx, binding) {
			return
		}
	}
	p.useProjectModel(*settings, func(ctx context.Context) projectSortModel {
		if client, _, _, ok := c.host.APIPoolClient(ctx, pool, "agent.triage", "project_sort"); ok {
			return client
		}
		return c.host.PurposeModelFor("agent.triage", "project_sort")
	})
}

func (p *projectSortPass) useProjectModel(settings projectModelSortSettings, call func(context.Context) projectSortModel) {
	thresholds, err := projectadapt.ModelThresholds(settings.SuggestThreshold, settings.AssignThreshold)
	if err != nil {
		return
	}
	m := &projectModelPass{call: call, thresholds: thresholds, budget: settings.HourlyCallBudget, first: make(map[string]string)}
	revisions := make(map[assistantwire.ProjectID]int64, len(p.projects))
	for _, candidate := range p.projects {
		revisions[candidate.ID] = candidate.Revision
		if candidate.Status == "active" {
			m.input.Projects = append(m.input.Projects, projectModelCandidate{
				ProjectID: candidate.ID, Name: candidate.Name, Aliases: candidate.Aliases,
				Description: candidate.Description, Scope: candidate.Scope,
				Folders: p.projectModelFolders(candidate),
			})
		}
	}
	if len(m.input.Projects) == 0 {
		return
	}
	m.catalog = db.ProjectCatalogRevision(revisions)
	m.revision = projectModelHash([]byte(strconv.FormatInt(p.set.Revision, 10) + "/" + m.catalog))
	p.model = m
}

// projectModelFolders lists a project's folder signals and enabled folder rules
// together with the machine each one is scoped to.
func (p *projectSortPass) projectModelFolders(project assistantwire.ProjectRecord) []projectModelFolder {
	var out []projectModelFolder
	add := func(f assistantwire.ProjectFolder) {
		item := projectModelFolder{MachineID: p.modelMachine(f.MachineID.String()), Pattern: strings.TrimSpace(f.Pattern)}
		if item.Pattern != "" && len(out) < projectModelMaxFolders && !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	for _, f := range project.Signals.Folders {
		add(f)
	}
	for _, rule := range p.set.Rules {
		if rule.Enabled && rule.ProjectID == project.ID {
			for _, f := range rule.Conditions.Folders {
				add(f)
			}
		}
	}
	return out
}

// modelMachine resolves a machine id to its physical id so items, folders and
// owner corrections name the same machine the same way.
func (p *projectSortPass) modelMachine(machine string) string {
	machine = strings.TrimSpace(machine)
	if machine == "" || machine == sessionRouteMachineAll {
		return machine
	}
	if p.service == nil || p.service.host == nil {
		return machine
	}
	if physical, _ := p.service.host.ResolvePhysicalMachine(machine); physical != "" {
		return physical
	}
	return machine
}

func (p *projectSortPass) activeModelProject(id assistantwire.ProjectID) *assistantwire.ProjectRecord {
	i := slices.IndexFunc(p.projects, func(candidate assistantwire.ProjectRecord) bool {
		return candidate.ID == id && candidate.Status == "active"
	})
	if i < 0 {
		return nil
	}
	return &p.projects[i]
}

func modelMayReplace(a assistantwire.ProjectAssignment) bool {
	return !a.Locked && a.State != "held_out" && (a.ProjectID == "" || a.Source == "model")
}

func sameProjectDecision(a, b assistantwire.ProjectAssignment) bool {
	return a.State == b.State && a.Source == b.Source && a.ProjectID == b.ProjectID &&
		a.Locked == b.Locked && a.UpdatedAt.Equal(b.UpdatedAt)
}

func (p *projectSortPass) modelEligible(ctx context.Context, record projectAttributeRecord, old assistantwire.ProjectAssignment) (bool, error) {
	kind, id := record.subject.Canonical()
	if kind == "todo" {
		return true, nil
	}
	if kind == "session" && p.service.assistantOwnSession(ctx, string(id)) {
		// The assistant's own conversations (main, leaders, its scheduled runs) are not work to file.
		return false, nil
	}
	effective, err := p.service.effectiveProjectWithSnapshot(ctx, p.store, record.subject, old, &p.snapshot)
	return err == nil && (effective == nil || effective.Path == "own" && old.Source == "model"), err
}

func (p *projectSortPass) queueModel(ctx context.Context, record projectAttributeRecord, old assistantwire.ProjectAssignment) error {
	if ok, err := p.modelEligible(ctx, record, old); !ok || err != nil {
		return err
	}
	kind, _ := record.subject.Canonical()
	text := p.modelText(ctx, record)
	if text.Title == "" && text.Notes == "" && text.FirstPrompt == "" && text.CWD == "" && len(text.Repos) == 0 &&
		text.Branch == "" && text.Summary == "" && text.Source == "" && text.Sender == "" && text.Preview == "" {
		return nil
	}
	subject := projectModelSubject{record: record, old: old, text: text, version: text.version()}
	switch {
	case kind == "inbox_item":
		p.model.inbox = append(p.model.inbox, subject)
		if len(p.model.inbox) >= projectModelBatchSize {
			return p.flushModelInbox(ctx)
		}
		return nil
	case kind == "session" && p.model.batchSessions:
		p.model.sessions = append(p.model.sessions, subject)
		if len(p.model.sessions) >= projectModelBatchSize {
			return p.flushModelSessions(ctx)
		}
		return nil
	default:
		return p.runModelSort(ctx, []projectModelSubject{subject})
	}
}

func (p *projectSortPass) flushModelSessions(ctx context.Context) error {
	if p.model == nil || len(p.model.sessions) == 0 {
		return nil
	}
	subjects := p.model.sessions
	p.model.sessions = nil
	return p.runModelSort(ctx, subjects)
}

func (p *projectSortPass) flushModelInbox(ctx context.Context) error {
	if p.model == nil || len(p.model.inbox) == 0 {
		return nil
	}
	subjects := p.model.inbox
	p.model.inbox = nil
	return p.runModelSort(ctx, subjects)
}

func (p *projectSortPass) flushModelBatches(ctx context.Context) error {
	if err := p.flushModelSessions(ctx); err != nil {
		return err
	}
	return p.flushModelInbox(ctx)
}

func projectModelHash(raw []byte) string {
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func (t projectModelText) version() string {
	raw, _ := json.Marshal(t)
	return projectModelHash(raw)
}

func (p *projectSortPass) modelText(ctx context.Context, r projectAttributeRecord) projectModelText {
	a := r.attrs
	t := projectModelText{Kind: a.Kind, Title: clipRunesTo(a.Title, 600)}
	switch a.Kind {
	case "session":
		t.CWD, t.Branch = a.Folder, a.Branch
		t.MachineID = p.modelMachine(a.Machine)
		for _, repo := range a.Repos {
			if repo != "" && !slices.Contains(t.Repos, repo) {
				t.Repos = append(t.Repos, repo)
			}
		}
		t.Summary = clipRunesTo(a.Summary, 1500)
		var ref [2]string
		_, id := r.subject.Canonical()
		if json.Unmarshal([]byte(id), &ref) == nil {
			t.FirstPrompt, t.Summary = p.sessionModelText(ctx, ref, t.Summary)
		}
	case "todo":
		t.Notes = clipRunesTo(a.Summary, 2500)
	case "inbox_item":
		if len(a.Channels) > 0 {
			t.Source = a.Channels[0]
		}
		t.Sender, t.Summary, t.Preview = clipRunesTo(r.sender, 300), clipRunesTo(a.Summary, 1000), clipRunesTo(r.preview, 1000)
	}
	return t
}

func (p *projectSortPass) sessionModelText(ctx context.Context, ref [2]string, summary string) (string, string) {
	c := p.service
	key := runtimeListID(ref[0], ref[1])
	first, cached := p.model.first[key]
	st, hasStore := c.host.Store().(interface {
		ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error)
		ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]conversationlog.Item, error)
	})
	var h *db.ConversationHistory
	if hasStore {
		if got, err := st.ConversationHistory(ctx, ref[0], ref[1]); err == nil {
			h = got
		}
	}
	history := ""
	if h != nil {
		history = h.History
		if h.SummaryKnown && h.Summary != "" {
			summary = clipRunesTo(h.Summary, 1500)
		}
	}
	now := firstMessageNow()
	if !cached {
		first, cached = c.sorting.firstMessages.get(key, history, now)
	}
	read := !cached // only a fresh read of the source is remembered across passes
	if !cached && h != nil && h.History != "" && conversationlog.Covers(h.Coverage, 0, 1) {
		rows, _ := st.ConversationItems(ctx, ref[0], ref[1], h.History, 0, 500, 500, false)
		for _, row := range rows {
			if it := row.Item; it.Role == "user" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" {
				first = it.Text
				break
			}
		}
	}
	if !cached && first == "" && c.host.HasHub() {
		if device, ok := c.host.Device(ctx, ref[0]); ok && device.Online {
			first, _ = c.host.FirstMessage(ctx, ref[0], ref[1])
		}
	}
	first = clipRunesTo(first, 300)
	p.model.first[key] = first
	if read {
		c.sorting.firstMessages.put(key, history, first, now)
	}
	return first, summary
}

func (p *projectSortPass) loadModelCorrections(ctx context.Context) {
	m := p.model
	m.primed = true
	events, err := p.store.ProjectOwnerCorrections(ctx)
	if err != nil {
		p.service.host.Logf("project model sorter: read owner corrections: %v", err)
		return
	}
	seen := make(map[projectSortKey]bool)
	for _, event := range events {
		key := projectSortKey{event.SubjectKind, string(event.SubjectID)}
		if seen[key] {
			continue
		}
		seen[key] = true
		if event.ProjectID != "" && p.activeModelProject(event.ProjectID) == nil {
			continue
		}
		subject, err := p.service.projectSubject(key.kind, key.id)
		if err != nil {
			continue
		}
		record, err := p.projectAttributes(ctx, subject)
		if err == nil && record != nil {
			m.input.Corrections = append(m.input.Corrections, projectModelCorrection{
				Item: p.modelText(ctx, *record), ProjectID: event.ProjectID,
			})
		}
	}
}

func (p *projectSortPass) runModelSort(ctx context.Context, subjects []projectModelSubject) error {
	return p.runModelSortWithOptions(ctx, subjects, p.model.budget, projectModelTimeout, "")
}

func appendRoutingContext(text projectModelText, extraContext string) projectModelText {
	extra := strings.TrimSpace(extraContext)
	if extra == "" {
		return text
	}
	if text.Summary == "" {
		text.Summary = clipRunesTo(extra, 1500)
		return text
	}
	if !strings.Contains(text.Summary, extra) {
		text.Summary = clipRunesTo(text.Summary+"\n"+extra, 1500)
	}
	return text
}

func (p *projectSortPass) runModelSortWithOptions(ctx context.Context, subjects []projectModelSubject, budget int, timeout time.Duration, extraContext string) error {
	m := p.model
	inputs := make([]db.ProjectModelInput, len(subjects))
	for i, subject := range subjects {
		inputs[i] = db.ProjectModelInput{Subject: subject.record.subject, Version: subject.version}
	}
	claimed, err := p.store.ReserveProjectModelCall(ctx, m.revision, inputs, budget, time.Now().UTC())
	if err != nil || len(claimed) == 0 {
		return err
	}
	if !m.primed {
		p.loadModelCorrections(ctx)
	}
	input := m.input
	for _, i := range claimed {
		input.Items = append(input.Items, subjects[i].text)
	}
	lang := ""
	if p.service.host.HasHub() {
		lang = answerLanguage(string(p.service.host.Lang(ctx)))
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	results, err := askProjectModel(tctx, m.call(tctx), lang, input)
	cancel()
	if err != nil && ctx.Err() == nil {
		// A provider response can contain the owner's text. Keep it out of the log.
		p.service.host.Logf("project model sorter: no usable verdict")
	}
	// Revalidate the evidence against graph changes made while waiting for the provider.
	p.snapshot.invalidate()
	for index, i := range claimed {
		subject := subjects[i]
		fresh, err := p.projectAttributes(ctx, subject.record.subject)
		if err != nil {
			return err
		}
		if fresh == nil {
			if extraContext == "" {
				continue
			}
			fallback := subject.record
			fresh = &fallback
		}
		attrs := fresh.evaluableAttributes()
		rule, err := p.evaluate(ctx, attrs, false)
		if err != nil {
			return err
		}
		if rule.MatchedRule != nil || subject.version != appendRoutingContext(p.modelText(ctx, *fresh), extraContext).version() {
			continue
		}
		if ok, err := p.modelEligible(ctx, *fresh, subject.old); !ok || err != nil {
			if err != nil {
				return err
			}
			continue
		}
		var verdict projectModelVerdict
		if results != nil {
			verdict = results[index]
		}
		if p.activeModelProject(verdict.ProjectID) == nil {
			verdict = projectModelVerdict{}
		}
		proposal := projectadapt.ProposeModelFiling(m.thresholds, verdict.ProjectID, verdict.Confidence, clipRunesTo(strings.TrimSpace(verdict.Reason), 300))
		if _, err := p.apply(ctx, *fresh, subject.old, proposal, true, false, nil); err != nil {
			return err
		}
	}
	return ctx.Err()
}

type projectModelVerdict struct {
	ProjectID  assistantwire.ProjectID
	Confidence float64
	Reason     string
}

var errProjectModelJSON = errors.New("invalid project sorter JSON")

func askProjectModel(ctx context.Context, model projectSortModel, lang string, input projectModelInput) ([]projectModelVerdict, error) {
	batch := len(input.Items) > 1
	system := prompts.RenderProjectSort(prompts.ProjectSort{Language: lang, Batch: batch})
	user, _ := json.Marshal(input)
	raw, err := model.Complete(ctx, system, string(user), 400*len(input.Items))
	if err != nil {
		return nil, err
	}
	rows := []json.RawMessage{json.RawMessage(raw)}
	if batch {
		fields, err := projectModelObject([]byte(raw), "results")
		if err != nil || json.Unmarshal(fields["results"], &rows) != nil || len(rows) != len(input.Items) {
			return nil, errProjectModelJSON
		}
	}
	out := make([]projectModelVerdict, len(rows))
	for i, row := range rows {
		fields, err := projectModelObject(row, "project_id", "confidence", "reason")
		if err != nil {
			return nil, err
		}
		verdict := &out[i]
		if json.Unmarshal(fields["project_id"], &verdict.ProjectID) != nil ||
			json.Unmarshal(fields["confidence"], &verdict.Confidence) != nil ||
			json.Unmarshal(fields["reason"], &verdict.Reason) != nil ||
			verdict.Confidence < 0 || verdict.Confidence > 1 || strings.ContainsRune(verdict.Reason, 0) {
			return nil, errProjectModelJSON
		}
	}
	return out, nil
}

func projectModelObject(raw []byte, keys ...string) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, errProjectModelJSON
	}
	fields := make(map[string]json.RawMessage, len(keys))
	for d.More() {
		t, err := d.Token()
		key, ok := t.(string)
		if err != nil || !ok || !slices.Contains(keys, key) || fields[key] != nil {
			return nil, errProjectModelJSON
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil || bytes.Equal(value, []byte("null")) {
			return nil, errProjectModelJSON
		}
		fields[key] = value
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') || len(fields) != len(keys) {
		return nil, errProjectModelJSON
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errProjectModelJSON
	}
	return fields, nil
}

// assistantOwnSession: the session subject id ([machine, session]) is one of the assistant's own conversations, which
// the model sorter never files: the main conversation, the background supervisor, a leader, or any session the hub
// lists as an assistant conversation.
func (c *Component) assistantOwnSession(ctx context.Context, id string) bool {
	var ref [2]string
	if err := json.Unmarshal([]byte(id), &ref); err != nil || ref[1] == "" {
		return false
	}
	cfg := c.host.Settings(ctx)
	if ref[1] == cfg.main || ref[1] == cfg.backgroundSupervisor || slices.Contains(cfg.leaders, ref[1]) {
		return true
	}
	row, ok := c.host.DecoratedSession(c.host.Canonical(ref[0]), ref[1])
	return ok && row.Assistant
}

// sortSessionForRouting runs an immediate fallback classification for an unsorted session right
// before a delivery would fall back to the General Master. It respects locked/held_out filings,
// uses the delivery context (such as an interaction card's question text) as additional evidence,
// and draws from a small reserve above the background hourly call budget so active reviews are
// not starved by historical backlog.
func (c *Component) sortSessionForRouting(ctx context.Context, machine, sessionID, extraContext string) bool {
	if machine == "" || sessionID == "" {
		return false
	}
	machine, _ = c.host.ResolvePhysicalMachine(machine)
	subject, err := c.projectSubject("session", runtimeListID(machine, sessionID))
	if err != nil {
		return false
	}
	store := c.projectStore()
	p, err := c.projectRulePass(ctx, store)
	if err != nil || len(p.projects) == 0 {
		return false
	}
	root, err := p.isRoot(ctx, subject)
	if err != nil || !root {
		return false
	}
	old, err := p.projectAssignmentOrEmpty(ctx, subject)
	if err != nil || old.Locked || old.State == "held_out" {
		return false
	}
	if old.State == "assigned" && old.ProjectID != "" && p.activeModelProject(old.ProjectID) != nil {
		return true
	}
	record, err := p.projectAttributes(ctx, subject)
	if err != nil {
		return false
	}
	extra := strings.TrimSpace(extraContext)
	if record == nil {
		if extra == "" {
			return false
		}
		record = &projectAttributeRecord{
			subject: subject,
			attrs: assistantwire.ProjectRuleAttributes{
				Kind:    "session",
				Machine: machine,
				Summary: clipRunesTo(extra, 1500),
			},
		}
	}
	defer func() {
		if p.changed {
			c.broadcastTreeChanged(ctx)
		}
	}()
	if record.canEvaluate(old) {
		result, err := p.evaluate(ctx, record.evaluableAttributes(), false)
		if err != nil {
			return false
		}
		if result.MatchedRule != nil {
			if _, err := p.apply(ctx, *record, old, projectadapt.ProposeRuleFiling(result), false, false, result.MatchedRule); err != nil {
				return false
			}
			after, err := p.projectAssignmentOrEmpty(ctx, subject)
			return err == nil && after.State == "assigned" && after.ProjectID != ""
		}
	}
	p.configureModel(ctx)
	if p.model == nil || !modelMayReplace(old) {
		return false
	}
	if ok, err := p.modelEligible(ctx, *record, old); !ok || err != nil {
		return false
	}
	text := appendRoutingContext(p.modelText(ctx, *record), extra)
	if text.Title == "" && text.Notes == "" && text.FirstPrompt == "" && text.CWD == "" && len(text.Repos) == 0 &&
		text.Branch == "" && text.Summary == "" && text.Source == "" && text.Sender == "" && text.Preview == "" {
		return false
	}
	item := projectModelSubject{record: *record, old: old, text: text, version: text.version()}
	if err := p.runModelSortWithOptions(ctx, []projectModelSubject{item}, p.model.budget+projectModelFallbackReserve, projectModelFallbackTimeout, extra); err != nil {
		return false
	}
	after, err := p.projectAssignmentOrEmpty(ctx, subject)
	return err == nil && after.State == "assigned" && after.ProjectID != ""
}
