package projects

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Project streams are a project's second-level topic groups ("Directions" in the apps). The project's manager keeps
// them; each Issue (a to-do) may belong to one. They never name a leader conversation: a project's
// MasterDirectionID and a to-do's direction_id keep doing that.

const (
	streamNameLimit        = 80
	streamDescriptionLimit = 2000
)

var (
	errStreamInput        = i18n.Err("project-streams.invalid_input")
	errStreamNotFound     = i18n.Err("project-streams.not_found")
	errStreamConflict     = i18n.Err("project-streams.conflict")
	errStreamLimit        = i18n.Err("project-streams.limit")
	errStreamArchived     = i18n.Err("project-streams.archived")
	errStreamOtherProject = i18n.Err("project-streams.other_project")
)

// streamStore is where streams, Issue memberships and the intake ledger live: Postgres, or streamBook without it.
type streamStore interface {
	ListProjectStreams(context.Context, assistantwire.ProjectID) ([]assistantwire.ProjectStream, error)
	GetProjectStream(context.Context, assistantwire.ProjectStreamID) (assistantwire.ProjectStream, error)
	CreateProjectStream(context.Context, assistantwire.ProjectStream) (assistantwire.ProjectStream, error)
	UpdateProjectStream(context.Context, assistantwire.ProjectID, assistantwire.ProjectStreamID, assistantwire.ProjectStreamPatch, time.Time) (assistantwire.ProjectStream, error)
	SetTodoProjectStream(context.Context, string, assistantwire.ProjectStreamID) error
	TodoProjectStreams(context.Context) (map[string]assistantwire.ProjectStreamID, error)
	ProjectIntakeWakes(context.Context, assistantwire.ProjectID) (map[string]db.ProjectIntakeWake, error)
	RecordProjectIntakeWakes(context.Context, assistantwire.ProjectID, []db.ProjectIntakeWake) error
}

func (c *Component) streamStore() streamStore {
	if st, ok := c.host.Store().(interface{ Projects() db.ProjectStore }); ok {
		return st.Projects()
	}
	return &c.streams
}

// streamBook is the store-less fallback, with the same rules as the tables.
type streamBook struct {
	mu      sync.Mutex
	streams map[assistantwire.ProjectStreamID]assistantwire.ProjectStream
	members map[string]assistantwire.ProjectStreamID
	wakes   map[assistantwire.ProjectID]map[string]db.ProjectIntakeWake
}

func (b *streamBook) ListProjectStreams(_ context.Context, project assistantwire.ProjectID) ([]assistantwire.ProjectStream, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []assistantwire.ProjectStream
	for _, s := range b.streams {
		if s.ProjectID == project {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, compareStreams)
	return out, nil
}

func (b *streamBook) GetProjectStream(_ context.Context, id assistantwire.ProjectStreamID) (assistantwire.ProjectStream, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.streams[id]
	if !ok {
		return s, db.ErrProjectStreamNotFound
	}
	return s, nil
}

func (b *streamBook) activeNameTakenLocked(project assistantwire.ProjectID, id assistantwire.ProjectStreamID, name string) bool {
	for _, s := range b.streams {
		if s.ID != id && s.ProjectID == project && s.Status == assistantwire.ProjectStreamActive &&
			strings.EqualFold(strings.TrimSpace(s.Name), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}

func (b *streamBook) CreateProjectStream(_ context.Context, in assistantwire.ProjectStream) (assistantwire.ProjectStream, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.streams == nil {
		b.streams = map[assistantwire.ProjectStreamID]assistantwire.ProjectStream{}
	}
	count, last := 0, 0
	for _, s := range b.streams {
		if s.ProjectID == in.ProjectID {
			count, last = count+1, max(last, s.SortOrder)
		}
	}
	if count >= assistantwire.ProjectStreamLimit {
		return in, db.ErrProjectStreamLimit
	}
	if _, dup := b.streams[in.ID]; dup || b.activeNameTakenLocked(in.ProjectID, "", in.Name) {
		return in, db.ErrProjectStreamConflict
	}
	if in.SortOrder == 0 {
		in.SortOrder = last + 1
	}
	in.Name, in.UpdatedAt = strings.TrimSpace(in.Name), in.CreatedAt
	b.streams[in.ID] = in
	return in, nil
}

func (b *streamBook) UpdateProjectStream(_ context.Context, project assistantwire.ProjectID, id assistantwire.ProjectStreamID,
	patch assistantwire.ProjectStreamPatch, at time.Time) (assistantwire.ProjectStream, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.streams[id]
	if !ok || s.ProjectID != project {
		return s, db.ErrProjectStreamNotFound
	}
	if patch.Name != nil {
		s.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.Description != nil {
		s.Description = *patch.Description
	}
	if patch.Status != nil {
		s.Status = *patch.Status
	}
	if patch.SortOrder != nil {
		s.SortOrder = *patch.SortOrder
	}
	if s.Status == assistantwire.ProjectStreamActive && b.activeNameTakenLocked(project, id, s.Name) {
		return s, db.ErrProjectStreamConflict
	}
	s.UpdatedAt = at
	b.streams[id] = s
	return s, nil
}

func (b *streamBook) SetTodoProjectStream(_ context.Context, id string, stream assistantwire.ProjectStreamID) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.members == nil {
		b.members = map[string]assistantwire.ProjectStreamID{}
	}
	if stream == "" {
		delete(b.members, id)
		return nil
	}
	s, ok := b.streams[stream]
	if !ok {
		return db.ErrProjectStreamNotFound
	}
	if s.Status != assistantwire.ProjectStreamActive {
		return db.ErrProjectStreamArchived
	}
	b.members[id] = stream
	return nil
}

func (b *streamBook) TodoProjectStreams(context.Context) (map[string]assistantwire.ProjectStreamID, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.members), nil
}

func (b *streamBook) ProjectIntakeWakes(_ context.Context, project assistantwire.ProjectID) (map[string]db.ProjectIntakeWake, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.wakes[project]), nil
}

func (b *streamBook) RecordProjectIntakeWakes(_ context.Context, project assistantwire.ProjectID, wakes []db.ProjectIntakeWake) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.wakes == nil {
		b.wakes = map[assistantwire.ProjectID]map[string]db.ProjectIntakeWake{}
	}
	if b.wakes[project] == nil {
		b.wakes[project] = map[string]db.ProjectIntakeWake{}
	}
	for _, w := range wakes {
		b.wakes[project][w.TodoID] = w
	}
	return nil
}

func compareStreams(a, b assistantwire.ProjectStream) int {
	return cmp.Or(cmp.Compare(a.SortOrder, b.SortOrder), a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
}

// streamError maps the store's errors to the user-facing ones.
func streamError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, db.ErrProjectStreamNotFound), errors.Is(err, db.ErrProjectNotFound):
		return errStreamNotFound
	case errors.Is(err, db.ErrProjectStreamConflict):
		return errStreamConflict
	case errors.Is(err, db.ErrProjectStreamLimit):
		return errStreamLimit
	case errors.Is(err, db.ErrProjectStreamArchived):
		return errStreamArchived
	}
	return err
}

// liveProject resolves a live project by its ID, name or manager direction ID.
func (c *Component) liveProject(ctx context.Context, ref string) (assistantwire.ProjectRecord, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return assistantwire.ProjectRecord{}, errStreamInput
	}
	if p, err := c.projectStore().GetProject(ctx, assistantwire.ProjectID(ref)); err == nil {
		if retiredProject(p) {
			return p, errStreamNotFound
		}
		return p, nil
	} else if !errors.Is(err, db.ErrProjectNotFound) {
		return p, err
	}
	list, err := c.projectStore().ListProjects(ctx)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	for _, p := range list {
		if !retiredProject(p) && (p.MasterDirectionID.String() == ref || strings.EqualFold(strings.TrimSpace(p.Name), ref)) {
			return p, nil
		}
	}
	return assistantwire.ProjectRecord{}, errStreamNotFound
}

func validStreamName(name string) bool {
	name = strings.TrimSpace(name)
	return name != "" && utf8.RuneCountInString(name) <= streamNameLimit && !strings.ContainsAny(name, "\r\n")
}

func validStreamPatch(p assistantwire.ProjectStreamPatch) bool {
	if p.Name == nil && p.Description == nil && p.Status == nil && p.SortOrder == nil {
		return false
	}
	if p.Name != nil && !validStreamName(*p.Name) {
		return false
	}
	if p.Description != nil && utf8.RuneCountInString(*p.Description) > streamDescriptionLimit {
		return false
	}
	return p.Status == nil || *p.Status == assistantwire.ProjectStreamActive || *p.Status == assistantwire.ProjectStreamArchived
}

// ListStreams returns a live project's streams, archived ones only when asked.
func (c *Component) ListStreams(ctx context.Context, projectRef string, includeArchived bool) (assistantwire.ProjectRecord, []assistantwire.ProjectStream, error) {
	p, err := c.liveProject(ctx, projectRef)
	if err != nil {
		return p, nil, err
	}
	all, err := c.streamStore().ListProjectStreams(ctx, p.ID)
	if err != nil {
		return p, nil, streamError(err)
	}
	out := make([]assistantwire.ProjectStream, 0, len(all))
	for _, s := range all {
		if includeArchived || s.Status == assistantwire.ProjectStreamActive {
			out = append(out, s)
		}
	}
	return p, out, nil
}

// CreateStream adds an active stream to a live project; a zero sort order puts it last.
func (c *Component) CreateStream(ctx context.Context, projectRef, name, description string, sortOrder int) (assistantwire.ProjectStream, error) {
	if !validStreamName(name) || utf8.RuneCountInString(description) > streamDescriptionLimit {
		return assistantwire.ProjectStream{}, errStreamInput
	}
	p, err := c.liveProject(ctx, projectRef)
	if err != nil {
		return assistantwire.ProjectStream{}, err
	}
	now := time.Now().UTC()
	saved, err := c.streamStore().CreateProjectStream(ctx, assistantwire.ProjectStream{
		ID: assistantwire.ProjectStreamID("ps_" + randomHex(8)), ProjectID: p.ID, Name: strings.TrimSpace(name),
		Description: strings.TrimSpace(description), Status: assistantwire.ProjectStreamActive, SortOrder: sortOrder,
		CreatedAt: now, UpdatedAt: now,
	})
	return saved, streamError(err)
}

// UpdateStream changes a stream of a live project; archiving keeps its Issues' memberships, which the board then
// shows in the unfiled group.
func (c *Component) UpdateStream(ctx context.Context, projectRef string, id assistantwire.ProjectStreamID, patch assistantwire.ProjectStreamPatch) (assistantwire.ProjectStream, error) {
	if !validStreamPatch(patch) || strings.TrimSpace(string(id)) == "" {
		return assistantwire.ProjectStream{}, errStreamInput
	}
	if patch.Description != nil {
		d := strings.TrimSpace(*patch.Description)
		patch.Description = &d
	}
	p, err := c.liveProject(ctx, projectRef)
	if err != nil {
		return assistantwire.ProjectStream{}, err
	}
	saved, err := c.streamStore().UpdateProjectStream(ctx, p.ID, assistantwire.ProjectStreamID(strings.TrimSpace(string(id))), patch, time.Now().UTC())
	return saved, streamError(err)
}

// SetIssueStream files to-do id under stream, or clears it with "". A stream takes only its own project's Issues.
func (c *Component) SetIssueStream(ctx context.Context, id string, stream assistantwire.ProjectStreamID) error {
	id, stream = strings.TrimSpace(id), assistantwire.ProjectStreamID(strings.TrimSpace(string(stream)))
	if id == "" {
		return errStreamInput
	}
	if stream != "" {
		s, err := c.streamStore().GetProjectStream(ctx, stream)
		if err != nil {
			return streamError(err)
		}
		if s.Status != assistantwire.ProjectStreamActive {
			return errStreamArchived
		}
		project, err := c.issueProject(ctx, id)
		if err != nil {
			return err
		}
		if project != string(s.ProjectID) {
			return errStreamOtherProject
		}
	}
	return streamError(c.streamStore().SetTodoProjectStream(ctx, id, stream))
}

// issueProject is the project folder an Issue shows in ("" when it is no project's Issue).
func (c *Component) issueProject(ctx context.Context, id string) (string, error) {
	ws, err := c.readIssueWorkspace(ctx, true)
	if err != nil {
		return "", err
	}
	for pid, issues := range ws.Issues {
		if slices.ContainsFunc(issues, func(iv projectIssue) bool { return iv.ID == id }) {
			return pid, nil
		}
	}
	todos, err := c.host.IssueTodos(ctx)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(todos, func(t IssueTodo) bool { return t.id == id }) {
		return "", nil
	}
	return "", errIssueNotFound
}
