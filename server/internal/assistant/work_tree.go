package assistant

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Work tree (Project -> Issue / Direct Session -> Resource Entities):
// Stored in settings (execution.worktree / execution.worktree.state) to preserve the empty-DB migration invariant.
// Sessions may attach directly to a Project or aggregate under an Issue; Resources (MR, doc, link, branch, note)
// may attach to any Project, Issue, or Session.

const (
	workTreeKey      = "execution.worktree"       // proto.WorkTreeConfig
	workTreeStateKey = "execution.worktree.state" // workTreeState
	maxWorkProjects  = 64
	maxWorkIssues    = 512
	maxWorkSessions  = 1024
	maxWorkResources = 2048
)

type workTreeState struct {
	Revision int64     `json:"revision"`
	Updated  time.Time `json:"updated,omitempty"`
}

func (s *Service) readWorkTree(ctx context.Context) (proto.WorkTreeConfig, workTreeState, error) {
	var cfg proto.WorkTreeConfig
	var stState workTreeState
	st := s.store()
	if st == nil {
		return cfg, stState, nil
	}
	if _, err := memoSetting(ctx, st, workTreeKey, &cfg); err != nil {
		return cfg, stState, err
	}
	if _, err := memoSetting(ctx, st, workTreeStateKey, &stState); err != nil {
		return cfg, stState, err
	}
	return cfg, stState, nil
}

func (s *Service) storeWorkTree(ctx context.Context, cfg proto.WorkTreeConfig, stState workTreeState) error {
	st := s.store()
	if st == nil {
		return errors.New("settings store is unavailable")
	}
	values := map[string]any{
		workTreeKey:      cfg,
		workTreeStateKey: stState,
	}
	if batch, ok := st.(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		return batch.PutSettings(ctx, values)
	}
	for k, v := range values {
		if err := st.PutSetting(ctx, k, v); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) workTreeView(ctx context.Context) (proto.WorkTreeView, error) {
	cfg, stState, err := s.readWorkTree(ctx)
	if err != nil {
		return proto.WorkTreeView{}, err
	}
	projects := slices.Clone(cfg.Projects)
	if projects == nil {
		projects = []proto.WorkProject{}
	}
	issues := slices.Clone(cfg.Issues)
	if issues == nil {
		issues = []proto.WorkIssue{}
	}
	sessions := slices.Clone(cfg.Sessions)
	if sessions == nil {
		sessions = []proto.WorkSessionLink{}
	}
	resources := slices.Clone(cfg.Resources)
	if resources == nil {
		resources = []proto.WorkResource{}
	}

	// Enrich linked sessions with live state/model from connected machines when available.
	liveByKey := map[string]proto.Session{}
	for _, dev := range s.devices(ctx) {
		list, err := s.sessions(ctx, dev.ID)
		if err != nil {
			continue
		}
		for _, sess := range list {
			liveByKey[dev.ID+"\x00"+sess.SessionID] = sess
		}
	}
	for i := range sessions {
		if sessions[i].Machine != "" && sessions[i].SessionRef != "" {
			if live, ok := liveByKey[sessions[i].Machine+"\x00"+sessions[i].SessionRef]; ok {
				sessions[i].State = string(live.State)
				if sessions[i].Model == "" && live.Model != "" {
					sessions[i].Model = live.Model
				}
				if sessions[i].Runtime == "" && live.Agent != "" {
					sessions[i].Runtime = live.Agent
				}
				if sessions[i].Cwd == "" && live.Cwd != "" {
					sessions[i].Cwd = live.Cwd
				}
			}
		}
	}

	return proto.WorkTreeView{
		Revision:  stState.Revision,
		Projects:  projects,
		Issues:    issues,
		Sessions:  sessions,
		Resources: resources,
	}, nil
}

func cleanMachineDirs(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, v := range in {
		mk := strings.TrimSpace(k)
		mv := strings.TrimSpace(v)
		if mk != "" && mv != "" {
			out[mk] = mv
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Service) saveWorkProject(ctx context.Context, in proto.WorkProject) (proto.WorkProject, int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()

	cfg, stState, err := s.readWorkTree(ctx)
	if err != nil {
		return proto.WorkProject{}, 0, err
	}
	id := proto.WorkProjectID(strings.TrimSpace(in.ID.String()))
	if !execPoolIDPattern.MatchString(id.String()) {
		return proto.WorkProject{}, 0, i18n.Err("assistant-execution.err_pool_id", i18n.Args{"id": id.String()})
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = id.String()
	}
	out := proto.WorkProject{
		ID:          id,
		Name:        name,
		Description: strings.TrimSpace(in.Description),
		Repo:        strings.TrimSpace(in.Repo),
		Zone:        proto.TopologyZoneID(strings.TrimSpace(in.Zone.String())),
		Machines:    cleanUniqueStrings(in.Machines),
		MachineDirs: cleanMachineDirs(in.MachineDirs),
		DefaultPool: proto.ExecutionPoolID(strings.TrimSpace(in.DefaultPool.String())),
		Updated:     time.Now().UTC(),
	}
	idx := slices.IndexFunc(cfg.Projects, func(p proto.WorkProject) bool { return p.ID == id })
	if idx < 0 {
		if len(cfg.Projects) >= maxWorkProjects {
			return proto.WorkProject{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "projects"})
		}
		cfg.Projects = append(cfg.Projects, out)
	} else {
		cfg.Projects[idx] = out
	}
	slices.SortFunc(cfg.Projects, func(a, b proto.WorkProject) int { return cmp.Compare(a.ID, b.ID) })
	stState.Revision++
	stState.Updated = out.Updated
	if err := s.storeWorkTree(ctx, cfg, stState); err != nil {
		return proto.WorkProject{}, 0, err
	}
	return out, stState.Revision, nil
}

func (s *Service) deleteWorkProject(ctx context.Context, id proto.WorkProjectID) (int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()

	cfg, stState, err := s.readWorkTree(ctx)
	if err != nil {
		return 0, err
	}
	idx := slices.IndexFunc(cfg.Projects, func(p proto.WorkProject) bool { return p.ID == id })
	if idx < 0 {
		return 0, errPoolNotFound
	}
	cfg.Projects = slices.Delete(cfg.Projects, idx, idx+1)
	// Remove child issues, detach sessions back to unassigned, and clean project/issue resources.
	removedIssues := map[proto.WorkIssueID]bool{}
	cfg.Issues = slices.DeleteFunc(cfg.Issues, func(is proto.WorkIssue) bool {
		if is.Project == id {
			removedIssues[is.ID] = true
			return true
		}
		return false
	})
	for i := range cfg.Sessions {
		if cfg.Sessions[i].Project == id {
			cfg.Sessions[i].Project = ""
			cfg.Sessions[i].Issue = ""
		}
	}
	cfg.Resources = slices.DeleteFunc(cfg.Resources, func(r proto.WorkResource) bool {
		if r.TargetKind == proto.WorkTargetProject && r.TargetRef.String() == id.String() {
			return true
		}
		if r.TargetKind == proto.WorkTargetIssue && removedIssues[proto.WorkIssueID(r.TargetRef.String())] {
			return true
		}
		return false
	})
	stState.Revision++
	stState.Updated = time.Now().UTC()
	return stState.Revision, s.storeWorkTree(ctx, cfg, stState)
}

func (s *Service) saveWorkIssue(ctx context.Context, in proto.WorkIssue) (proto.WorkIssue, int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()

	cfg, stState, err := s.readWorkTree(ctx)
	if err != nil {
		return proto.WorkIssue{}, 0, err
	}
	id := proto.WorkIssueID(strings.TrimSpace(in.ID.String()))
	if !execPoolIDPattern.MatchString(id.String()) {
		return proto.WorkIssue{}, 0, i18n.Err("assistant-execution.err_pool_id", i18n.Args{"id": id.String()})
	}
	proj := proto.WorkProjectID(strings.TrimSpace(in.Project.String()))
	if !slices.ContainsFunc(cfg.Projects, func(p proto.WorkProject) bool { return p.ID == proj }) {
		return proto.WorkIssue{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "project"})
	}
	parent := proto.WorkIssueID(strings.TrimSpace(in.Parent.String()))
	if parent != "" {
		if parent == id || !slices.ContainsFunc(cfg.Issues, func(is proto.WorkIssue) bool { return is.ID == parent && is.Project == proj }) {
			return proto.WorkIssue{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "parent"})
		}
	}
	status := in.Status
	if status == "" {
		status = proto.WorkIssueOpen
	}
	if !status.Valid() {
		return proto.WorkIssue{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "status"})
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = id.String()
	}
	now := time.Now().UTC()
	out := proto.WorkIssue{
		ID:          id,
		Project:     proj,
		Parent:      parent,
		Title:       title,
		Description: strings.TrimSpace(in.Description),
		Status:      status,
		Pool:        proto.ExecutionPoolID(strings.TrimSpace(in.Pool.String())),
		Labels:      cleanUniqueStrings(in.Labels),
		Created:     now,
		Updated:     now,
	}
	idx := slices.IndexFunc(cfg.Issues, func(is proto.WorkIssue) bool { return is.ID == id })
	if idx < 0 {
		if len(cfg.Issues) >= maxWorkIssues {
			return proto.WorkIssue{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "issues"})
		}
		cfg.Issues = append(cfg.Issues, out)
	} else {
		if !cfg.Issues[idx].Created.IsZero() {
			out.Created = cfg.Issues[idx].Created
		}
		cfg.Issues[idx] = out
	}
	stState.Revision++
	stState.Updated = now
	if err := s.storeWorkTree(ctx, cfg, stState); err != nil {
		return proto.WorkIssue{}, 0, err
	}
	return out, stState.Revision, nil
}

func (s *Service) deleteWorkIssue(ctx context.Context, id proto.WorkIssueID) (int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()

	cfg, stState, err := s.readWorkTree(ctx)
	if err != nil {
		return 0, err
	}
	idx := slices.IndexFunc(cfg.Issues, func(is proto.WorkIssue) bool { return is.ID == id })
	if idx < 0 {
		return 0, errPoolNotFound
	}
	cfg.Issues = slices.Delete(cfg.Issues, idx, idx+1)
	// Lift child issues up to root and move sessions back to direct-under-Project (never lose sessions!).
	for i := range cfg.Issues {
		if cfg.Issues[i].Parent == id {
			cfg.Issues[i].Parent = ""
		}
	}
	for i := range cfg.Sessions {
		if cfg.Sessions[i].Issue == id {
			cfg.Sessions[i].Issue = ""
		}
	}
	cfg.Resources = slices.DeleteFunc(cfg.Resources, func(r proto.WorkResource) bool {
		return r.TargetKind == proto.WorkTargetIssue && r.TargetRef.String() == id.String()
	})
	stState.Revision++
	stState.Updated = time.Now().UTC()
	return stState.Revision, s.storeWorkTree(ctx, cfg, stState)
}

func (s *Service) saveWorkSession(ctx context.Context, in proto.WorkSessionLink) (proto.WorkSessionLink, int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()

	cfg, stState, err := s.readWorkTree(ctx)
	if err != nil {
		return proto.WorkSessionLink{}, 0, err
	}
	id := proto.WorkSessionID(strings.TrimSpace(in.ID.String()))
	if !execPoolIDPattern.MatchString(id.String()) {
		return proto.WorkSessionLink{}, 0, i18n.Err("assistant-execution.err_pool_id", i18n.Args{"id": id.String()})
	}
	proj := proto.WorkProjectID(strings.TrimSpace(in.Project.String()))
	issue := proto.WorkIssueID(strings.TrimSpace(in.Issue.String()))
	if issue != "" {
		isIdx := slices.IndexFunc(cfg.Issues, func(is proto.WorkIssue) bool { return is.ID == issue })
		if isIdx < 0 {
			return proto.WorkSessionLink{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "issue"})
		}
		// Aggregating a session into an issue automatically aligns its project.
		if proj == "" {
			proj = cfg.Issues[isIdx].Project
		} else if proj != cfg.Issues[isIdx].Project {
			return proto.WorkSessionLink{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "project"})
		}
	}
	if proj != "" && !slices.ContainsFunc(cfg.Projects, func(p proto.WorkProject) bool { return p.ID == proj }) {
		return proto.WorkSessionLink{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "project"})
	}
	now := time.Now().UTC()
	out := proto.WorkSessionLink{
		ID:         id,
		Project:    proj,
		Issue:      issue,
		Title:      cmp.Or(strings.TrimSpace(in.Title), id.String()),
		Machine:    strings.TrimSpace(in.Machine),
		SessionRef: strings.TrimSpace(in.SessionRef),
		Pool:       proto.ExecutionPoolID(strings.TrimSpace(in.Pool.String())),
		Runtime:    strings.TrimSpace(in.Runtime),
		Model:      strings.TrimSpace(in.Model),
		Cwd:        strings.TrimSpace(in.Cwd),
		State:      cmp.Or(strings.TrimSpace(in.State), "idle"),
		Updated:    now,
	}
	idx := slices.IndexFunc(cfg.Sessions, func(x proto.WorkSessionLink) bool { return x.ID == id })
	if idx < 0 {
		if len(cfg.Sessions) >= maxWorkSessions {
			return proto.WorkSessionLink{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "sessions"})
		}
		cfg.Sessions = append(cfg.Sessions, out)
	} else {
		cfg.Sessions[idx] = out
	}
	stState.Revision++
	stState.Updated = now
	if err := s.storeWorkTree(ctx, cfg, stState); err != nil {
		return proto.WorkSessionLink{}, 0, err
	}
	return out, stState.Revision, nil
}

func (s *Service) deleteWorkSession(ctx context.Context, id proto.WorkSessionID) (int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()

	cfg, stState, err := s.readWorkTree(ctx)
	if err != nil {
		return 0, err
	}
	idx := slices.IndexFunc(cfg.Sessions, func(x proto.WorkSessionLink) bool { return x.ID == id })
	if idx < 0 {
		return 0, errPoolNotFound
	}
	cfg.Sessions = slices.Delete(cfg.Sessions, idx, idx+1)
	cfg.Resources = slices.DeleteFunc(cfg.Resources, func(r proto.WorkResource) bool {
		return r.TargetKind == proto.WorkTargetSession && r.TargetRef.String() == id.String()
	})
	stState.Revision++
	stState.Updated = time.Now().UTC()
	return stState.Revision, s.storeWorkTree(ctx, cfg, stState)
}

func (s *Service) saveWorkResource(ctx context.Context, in proto.WorkResource) (proto.WorkResource, int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()

	cfg, stState, err := s.readWorkTree(ctx)
	if err != nil {
		return proto.WorkResource{}, 0, err
	}
	id := proto.WorkResourceID(strings.TrimSpace(in.ID.String()))
	if !execPoolIDPattern.MatchString(id.String()) {
		return proto.WorkResource{}, 0, i18n.Err("assistant-execution.err_pool_id", i18n.Args{"id": id.String()})
	}
	if !in.TargetKind.Valid() {
		return proto.WorkResource{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "target_kind"})
	}
	ref := proto.WorkTargetRef(strings.TrimSpace(in.TargetRef.String()))
	if ref == "" {
		return proto.WorkResource{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "target_ref"})
	}
	switch in.TargetKind {
	case proto.WorkTargetProject:
		if !slices.ContainsFunc(cfg.Projects, func(p proto.WorkProject) bool { return p.ID.String() == ref.String() }) {
			return proto.WorkResource{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "target_ref"})
		}
	case proto.WorkTargetIssue:
		if !slices.ContainsFunc(cfg.Issues, func(is proto.WorkIssue) bool { return is.ID.String() == ref.String() }) {
			return proto.WorkResource{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "target_ref"})
		}
	case proto.WorkTargetSession:
		if !slices.ContainsFunc(cfg.Sessions, func(se proto.WorkSessionLink) bool { return se.ID.String() == ref.String() }) {
			return proto.WorkResource{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "target_ref"})
		}
	}
	kind := in.Kind
	if kind == "" {
		kind = proto.WorkResourceLink
	}
	if !kind.Valid() {
		return proto.WorkResource{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "kind"})
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = cmp.Or(strings.TrimSpace(in.URL), id.String())
	}
	now := time.Now().UTC()
	out := proto.WorkResource{
		ID:         id,
		TargetKind: in.TargetKind,
		TargetRef:  ref,
		Kind:       kind,
		Title:      title,
		URL:        strings.TrimSpace(in.URL),
		Status:     strings.TrimSpace(in.Status),
		Summary:    strings.TrimSpace(in.Summary),
		Updated:    now,
	}
	idx := slices.IndexFunc(cfg.Resources, func(r proto.WorkResource) bool { return r.ID == id })
	if idx < 0 {
		if len(cfg.Resources) >= maxWorkResources {
			return proto.WorkResource{}, 0, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": id.String(), "field": "resources"})
		}
		cfg.Resources = append(cfg.Resources, out)
	} else {
		cfg.Resources[idx] = out
	}
	stState.Revision++
	stState.Updated = now
	if err := s.storeWorkTree(ctx, cfg, stState); err != nil {
		return proto.WorkResource{}, 0, err
	}
	return out, stState.Revision, nil
}

func (s *Service) deleteWorkResource(ctx context.Context, id proto.WorkResourceID) (int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()

	cfg, stState, err := s.readWorkTree(ctx)
	if err != nil {
		return 0, err
	}
	idx := slices.IndexFunc(cfg.Resources, func(r proto.WorkResource) bool { return r.ID == id })
	if idx < 0 {
		return 0, errPoolNotFound
	}
	cfg.Resources = slices.Delete(cfg.Resources, idx, idx+1)
	stState.Revision++
	stState.Updated = time.Now().UTC()
	return stState.Revision, s.storeWorkTree(ctx, cfg, stState)
}

// resolveWorkProjectPlacement resolves a Project by ID, Name, Repo, or any configured MachineDirs path, returning its
// allowed machines (union of zone machines, explicit machines, and MachineDirs keys) and its per-machine directory map.
func (s *Service) resolveWorkProjectPlacement(ctx context.Context, projectOrPath string) (*proto.WorkProject, []string) {
	needle := strings.ToLower(strings.TrimSpace(projectOrPath))
	if needle == "" {
		return nil, nil
	}
	wt, _, err := s.readWorkTree(ctx)
	if err != nil || len(wt.Projects) == 0 {
		return nil, nil
	}
	var matched *proto.WorkProject
	for i := range wt.Projects {
		p := &wt.Projects[i]
		if strings.ToLower(p.ID.String()) == needle || strings.ToLower(p.Name) == needle {
			matched = p
			break
		}
	}
	if matched == nil {
		for i := range wt.Projects {
			p := &wt.Projects[i]
			for _, dir := range p.MachineDirs {
				if dir != "" && strings.Contains(needle, strings.ToLower(dir)) {
					matched = p
					break
				}
			}
			if matched != nil {
				break
			}
			if p.Repo != "" && strings.Contains(needle, strings.ToLower(p.Repo)) {
				matched = p
				break
			}
		}
	}
	if matched == nil {
		return nil, nil
	}
	var allowed []string
	if matched.Zone != "" {
		if topo, _, err := s.readExecutionTopology(ctx); err == nil {
			for _, z := range topo.Zones {
				if z.ID == matched.Zone {
					allowed = append(allowed, z.Machines...)
					break
				}
			}
		}
	}
	allowed = append(allowed, matched.Machines...)
	for _, m := range slices.Sorted(maps.Keys(matched.MachineDirs)) {
		allowed = append(allowed, m)
	}
	return matched, cleanUniqueStrings(allowed)
}

// workTreeRoutes registers the Project -> Issue / Session -> Resource HTTP routes.
func (s *Service) workTreeRoutes() {
	full := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !fullRole(r) {
				apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-execution.err_pool_role"))
				return
			}
			fn(w, r)
		}
	}

	s.handle("GET /api/v1/work/tree", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.workTreeView(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, v)
	})

	s.handle("PUT /api/v1/work/projects/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		var in proto.WorkProject
		if err := decodeBody(w, r, &in, 1<<18); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		in.ID = proto.WorkProjectID(r.PathValue("id"))
		saved, rev, err := s.saveWorkProject(r.Context(), in)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "project": saved, "revision": rev})
	}))

	s.handle("DELETE /api/v1/work/projects/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		rev, err := s.deleteWorkProject(r.Context(), proto.WorkProjectID(r.PathValue("id")))
		if errors.Is(err, errPoolNotFound) {
			apierr.Write(w, http.StatusNotFound, poolErr(err))
			return
		}
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "revision": rev})
	}))

	s.handle("PUT /api/v1/work/issues/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		var in proto.WorkIssue
		if err := decodeBody(w, r, &in, 1<<18); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		in.ID = proto.WorkIssueID(r.PathValue("id"))
		saved, rev, err := s.saveWorkIssue(r.Context(), in)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "issue": saved, "revision": rev})
	}))

	s.handle("DELETE /api/v1/work/issues/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		rev, err := s.deleteWorkIssue(r.Context(), proto.WorkIssueID(r.PathValue("id")))
		if errors.Is(err, errPoolNotFound) {
			apierr.Write(w, http.StatusNotFound, poolErr(err))
			return
		}
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "revision": rev})
	}))

	s.handle("PUT /api/v1/work/sessions/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		var in proto.WorkSessionLink
		if err := decodeBody(w, r, &in, 1<<18); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		in.ID = proto.WorkSessionID(r.PathValue("id"))
		saved, rev, err := s.saveWorkSession(r.Context(), in)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "session": saved, "revision": rev})
	}))

	s.handle("DELETE /api/v1/work/sessions/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		rev, err := s.deleteWorkSession(r.Context(), proto.WorkSessionID(r.PathValue("id")))
		if errors.Is(err, errPoolNotFound) {
			apierr.Write(w, http.StatusNotFound, poolErr(err))
			return
		}
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "revision": rev})
	}))

	s.handle("PUT /api/v1/work/resources/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		var in proto.WorkResource
		if err := decodeBody(w, r, &in, 1<<18); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		in.ID = proto.WorkResourceID(r.PathValue("id"))
		saved, rev, err := s.saveWorkResource(r.Context(), in)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "resource": saved, "revision": rev})
	}))

	s.handle("DELETE /api/v1/work/resources/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		rev, err := s.deleteWorkResource(r.Context(), proto.WorkResourceID(r.PathValue("id")))
		if errors.Is(err, errPoolNotFound) {
			apierr.Write(w, http.StatusNotFound, poolErr(err))
			return
		}
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "revision": rev})
	}))
}
