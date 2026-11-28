package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	entityGraphSettingKey = "entities.graph"
	entityGraphStateKey   = "entities.graph.state"
)

var (
	errEntityNotFound = errors.New("entity not found")
	errEntityCycle    = errors.New("parent link would create a cycle")
)

type entityGraphDoc struct {
	Resources []proto.ResourceEntity `json:"resources"`
	Links     []proto.EntityLink     `json:"links"`
}

type entityGraphState struct {
	Revision int64 `json:"revision"`
}

func (s *Service) readEntityGraph(ctx context.Context) (entityGraphDoc, entityGraphState, error) {
	doc := entityGraphDoc{
		Resources: []proto.ResourceEntity{},
		Links:     []proto.EntityLink{},
	}
	var stState entityGraphState
	st := s.store()
	if st == nil {
		return doc, stState, nil
	}
	if _, err := st.Setting(ctx, entityGraphSettingKey, &doc); err != nil {
		return doc, stState, err
	}
	if _, err := st.Setting(ctx, entityGraphStateKey, &stState); err != nil {
		return doc, stState, err
	}
	if doc.Resources == nil {
		doc.Resources = []proto.ResourceEntity{}
	}
	if doc.Links == nil {
		doc.Links = []proto.EntityLink{}
	}
	return doc, stState, nil
}

func (s *Service) writeEntityGraph(ctx context.Context, doc entityGraphDoc, rev int64) error {
	st := s.store()
	if st == nil {
		return errors.New("settings store is unavailable")
	}
	slices.SortFunc(doc.Resources, func(a, b proto.ResourceEntity) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(doc.Links, func(a, b proto.EntityLink) int { return cmp.Compare(a.ID, b.ID) })
	values := map[string]any{
		entityGraphSettingKey: doc,
		entityGraphStateKey:   entityGraphState{Revision: rev},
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

func parseResourceEntityKind(raw proto.ResourceEntityKind) (proto.ResourceEntityKind, error) {
	k := proto.ResourceEntityKind(strings.TrimSpace(string(raw)))
	if k == "" {
		return proto.ResourceEntityLink, nil
	}
	switch k {
	case proto.ResourceEntityPR, proto.ResourceEntityIssue, proto.ResourceEntityDoc,
		proto.ResourceEntityBranch, proto.ResourceEntityCommit, proto.ResourceEntityLink, proto.ResourceEntityNote:
		return k, nil
	default:
		return "", fmt.Errorf("unsupported resource kind %q", raw)
	}
}

func parseEntityLinkRelation(raw proto.EntityLinkRelation) (proto.EntityLinkRelation, error) {
	r := proto.EntityLinkRelation(strings.TrimSpace(string(raw)))
	if r == "" {
		return proto.EntityLinkParent, nil
	}
	switch r {
	case proto.EntityLinkParent, proto.EntityLinkProduced, proto.EntityLinkReferences,
		proto.EntityLinkFixes, proto.EntityLinkContinues, proto.EntityLinkRelates:
		return r, nil
	default:
		return "", fmt.Errorf("unsupported link relation %q", raw)
	}
}

func (s *Service) listEntityResources(ctx context.Context, kind, uri, query string) (proto.EntityResourcesView, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()
	doc, st, err := s.readEntityGraph(ctx)
	if err != nil {
		return proto.EntityResourcesView{}, err
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	uri = strings.TrimSpace(uri)
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]proto.ResourceEntity, 0, len(doc.Resources))
	for _, r := range doc.Resources {
		if kind != "" && string(r.Kind) != kind {
			continue
		}
		if uri != "" && r.URI != uri {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(r.Title), q) &&
			!strings.Contains(strings.ToLower(r.URI), q) &&
			!strings.Contains(strings.ToLower(string(r.ID)), q) {
			continue
		}
		out = append(out, r)
	}
	return proto.EntityResourcesView{Revision: st.Revision, Resources: out}, nil
}

func (s *Service) upsertEntityResource(ctx context.Context, in proto.ResourceEntity) (proto.ResourceEntity, int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()
	id, err := proto.ValidateEntitySlug(string(in.ID))
	if err != nil {
		return proto.ResourceEntity{}, 0, err
	}
	kind, err := parseResourceEntityKind(in.Kind)
	if err != nil {
		return proto.ResourceEntity{}, 0, err
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return proto.ResourceEntity{}, 0, errors.New("resource title is required")
	}
	in.ID = proto.ResourceEntityID(id)
	in.Kind = kind
	in.URI = strings.TrimSpace(in.URI)
	in.Title = title
	in.Status = strings.TrimSpace(in.Status)
	in.Summary = strings.TrimSpace(in.Summary)
	in.Updated = time.Now().UTC()

	doc, st, err := s.readEntityGraph(ctx)
	if err != nil {
		return proto.ResourceEntity{}, 0, err
	}
	replaced := false
	for i := range doc.Resources {
		if doc.Resources[i].ID == in.ID {
			doc.Resources[i] = in
			replaced = true
			break
		}
	}
	if !replaced {
		doc.Resources = append(doc.Resources, in)
	}
	rev := st.Revision + 1
	if err := s.writeEntityGraph(ctx, doc, rev); err != nil {
		return proto.ResourceEntity{}, 0, err
	}
	return in, rev, nil
}

func (s *Service) deleteEntityResource(ctx context.Context, rawID string) (int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()
	id, err := proto.ValidateEntitySlug(rawID)
	if err != nil {
		return 0, err
	}
	resID := proto.ResourceEntityID(id)
	resRef := proto.ResourceEntityRef(resID)

	doc, st, err := s.readEntityGraph(ctx)
	if err != nil {
		return 0, err
	}
	found := false
	nextRes := make([]proto.ResourceEntity, 0, len(doc.Resources))
	for _, r := range doc.Resources {
		if r.ID == resID {
			found = true
			continue
		}
		nextRes = append(nextRes, r)
	}
	if !found {
		return 0, errEntityNotFound
	}
	nextLinks := make([]proto.EntityLink, 0, len(doc.Links))
	for _, l := range doc.Links {
		if l.From == resRef || l.To == resRef {
			continue
		}
		nextLinks = append(nextLinks, l)
	}
	doc.Resources = nextRes
	doc.Links = nextLinks
	rev := st.Revision + 1
	if err := s.writeEntityGraph(ctx, doc, rev); err != nil {
		return 0, err
	}
	return rev, nil
}

func parentLinkCreatesCycle(links []proto.EntityLink, cand proto.EntityLink) bool {
	if cand.Relation != proto.EntityLinkParent {
		return false
	}
	// Edge From -> To means From is parent of To. Cycle exists if From is reachable as a descendant of To.
	children := map[proto.EntityRef][]proto.EntityRef{}
	for _, l := range links {
		if l.ID == cand.ID || l.Relation != proto.EntityLinkParent {
			continue
		}
		children[l.From] = append(children[l.From], l.To)
	}
	children[cand.From] = append(children[cand.From], cand.To)

	seen := map[proto.EntityRef]bool{}
	queue := []proto.EntityRef{cand.To}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == cand.From {
			return true
		}
		if seen[cur] {
			continue
		}
		seen[cur] = true
		queue = append(queue, children[cur]...)
	}
	return false
}

func (s *Service) listEntityLinks(ctx context.Context, node, from, to, relation string) (proto.EntityLinksView, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()
	doc, st, err := s.readEntityGraph(ctx)
	if err != nil {
		return proto.EntityLinksView{}, err
	}
	node = strings.TrimSpace(node)
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	relation = strings.ToLower(strings.TrimSpace(relation))

	links := make([]proto.EntityLink, 0, len(doc.Links))
	wantedRes := map[proto.ResourceEntityID]bool{}
	noteRef := func(ref proto.EntityRef) {
		if rest, ok := strings.CutPrefix(string(ref), "resource:"); ok {
			wantedRes[proto.ResourceEntityID(rest)] = true
		}
	}
	for _, l := range doc.Links {
		if node != "" && string(l.From) != node && string(l.To) != node {
			continue
		}
		if from != "" && string(l.From) != from {
			continue
		}
		if to != "" && string(l.To) != to {
			continue
		}
		if relation != "" && string(l.Relation) != relation {
			continue
		}
		links = append(links, l)
		noteRef(l.From)
		noteRef(l.To)
	}
	res := make([]proto.ResourceEntity, 0, len(wantedRes))
	for _, r := range doc.Resources {
		if wantedRes[r.ID] {
			res = append(res, r)
		}
	}
	return proto.EntityLinksView{
		Revision:  st.Revision,
		Links:     links,
		Resources: res,
	}, nil
}

func (s *Service) upsertEntityLink(ctx context.Context, in proto.EntityLink) (proto.EntityLink, int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()
	id, err := proto.ValidateEntitySlug(string(in.ID))
	if err != nil {
		return proto.EntityLink{}, 0, err
	}
	from, err := proto.ValidateEntityRef(in.From)
	if err != nil {
		return proto.EntityLink{}, 0, err
	}
	to, err := proto.ValidateEntityRef(in.To)
	if err != nil {
		return proto.EntityLink{}, 0, err
	}
	if from == to {
		return proto.EntityLink{}, 0, errors.New("cannot link an entity to itself")
	}
	rel, err := parseEntityLinkRelation(in.Relation)
	if err != nil {
		return proto.EntityLink{}, 0, err
	}
	now := time.Now().UTC()
	in.ID = proto.EntityLinkID(id)
	in.From = from
	in.To = to
	in.Relation = rel
	in.Note = strings.TrimSpace(in.Note)
	in.Updated = now

	doc, st, err := s.readEntityGraph(ctx)
	if err != nil {
		return proto.EntityLink{}, 0, err
	}
	if parentLinkCreatesCycle(doc.Links, in) {
		return proto.EntityLink{}, 0, errEntityCycle
	}
	replaced := false
	for i := range doc.Links {
		if doc.Links[i].ID == in.ID {
			if doc.Links[i].Created.IsZero() {
				in.Created = now
			} else {
				in.Created = doc.Links[i].Created
			}
			doc.Links[i] = in
			replaced = true
			break
		}
	}
	if !replaced {
		in.Created = now
		doc.Links = append(doc.Links, in)
	}
	rev := st.Revision + 1
	if err := s.writeEntityGraph(ctx, doc, rev); err != nil {
		return proto.EntityLink{}, 0, err
	}
	return in, rev, nil
}

func (s *Service) deleteEntityLink(ctx context.Context, rawID string) (int64, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()
	id, err := proto.ValidateEntitySlug(rawID)
	if err != nil {
		return 0, err
	}
	linkID := proto.EntityLinkID(id)
	doc, st, err := s.readEntityGraph(ctx)
	if err != nil {
		return 0, err
	}
	found := false
	next := make([]proto.EntityLink, 0, len(doc.Links))
	for _, l := range doc.Links {
		if l.ID == linkID {
			found = true
			continue
		}
		next = append(next, l)
	}
	if !found {
		return 0, errEntityNotFound
	}
	doc.Links = next
	rev := st.Revision + 1
	if err := s.writeEntityGraph(ctx, doc, rev); err != nil {
		return 0, err
	}
	return rev, nil
}

// attachSessionStartLinks persists initial peer links requested on POST /api/v1/sessions.
func (s *Service) attachSessionStartLinks(ctx context.Context, sessRef proto.EntityRef, inputs []proto.EntityLinkInput) ([]proto.EntityLink, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	sessRef, err := proto.ValidateEntityRef(sessRef)
	if err != nil {
		return nil, err
	}
	var created []proto.EntityLink
	for idx, inp := range inputs {
		peer, err := proto.ValidateEntityRef(inp.Peer)
		if err != nil {
			return created, err
		}
		from, to := sessRef, peer
		if strings.EqualFold(strings.TrimSpace(inp.Direction), "from") {
			from, to = peer, sessRef
		}
		rel, err := parseEntityLinkRelation(inp.Relation)
		if err != nil {
			return created, err
		}
		lid := inp.ID
		if lid == "" {
			lid = proto.EntityLinkID(fmt.Sprintf("lnk-%x-%d", time.Now().UTC().UnixNano()&0xffffff, idx))
		}
		saved, _, err := s.upsertEntityLink(ctx, proto.EntityLink{
			ID:       lid,
			From:     from,
			To:       to,
			Relation: rel,
			Note:     inp.Note,
		})
		if err != nil {
			return created, err
		}
		created = append(created, saved)
	}
	return created, nil
}

func (s *Service) entityLinksRoutes() {
	writer := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !todoWriter(r) {
				apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-execution.err_pool_role"))
				return
			}
			fn(w, r)
		}
	}
	writeEntityErr := func(w http.ResponseWriter, err error) {
		switch {
		case errors.Is(err, errEntityNotFound):
			apierr.Write(w, http.StatusNotFound, err)
		case errors.Is(err, errEntityCycle):
			apierr.Write(w, http.StatusConflict, err)
		default:
			apierr.Write(w, http.StatusBadRequest, err)
		}
	}

	s.handle("GET /api/v1/entities/resources", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		v, err := s.listEntityResources(r.Context(), q.Get("kind"), q.Get("uri"), q.Get("q"))
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, v)
	})

	s.handle("PUT /api/v1/entities/resources/{id}", writer(func(w http.ResponseWriter, r *http.Request) {
		var in proto.ResourceEntity
		if err := decodeBody(w, r, &in, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		in.ID = proto.ResourceEntityID(r.PathValue("id"))
		saved, rev, err := s.upsertEntityResource(r.Context(), in)
		if err != nil {
			writeEntityErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "resource": saved, "revision": rev})
	}))

	s.handle("DELETE /api/v1/entities/resources/{id}", writer(func(w http.ResponseWriter, r *http.Request) {
		rev, err := s.deleteEntityResource(r.Context(), r.PathValue("id"))
		if err != nil {
			writeEntityErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "revision": rev})
	}))

	s.handle("GET /api/v1/entities/links", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		v, err := s.listEntityLinks(r.Context(), q.Get("node"), q.Get("from"), q.Get("to"), q.Get("relation"))
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, v)
	})

	s.handle("PUT /api/v1/entities/links/{id}", writer(func(w http.ResponseWriter, r *http.Request) {
		var in proto.EntityLink
		if err := decodeBody(w, r, &in, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		in.ID = proto.EntityLinkID(r.PathValue("id"))
		saved, rev, err := s.upsertEntityLink(r.Context(), in)
		if err != nil {
			writeEntityErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "link": saved, "revision": rev})
	}))

	s.handle("DELETE /api/v1/entities/links/{id}", writer(func(w http.ResponseWriter, r *http.Request) {
		rev, err := s.deleteEntityLink(r.Context(), r.PathValue("id"))
		if err != nil {
			writeEntityErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "revision": rev})
	}))
}
