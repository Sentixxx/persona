package roles

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/roleswire"
)

// Routes registers the owner-only roles API.
func (s *Service) Routes(handle func(pattern string, fn http.HandlerFunc)) {
	owner := func(pattern string, fn http.HandlerFunc) {
		handle(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !s.host.Full(r) {
				apierr.Write(w, http.StatusForbidden, errors.New(http.StatusText(http.StatusForbidden)))
				return
			}
			fn(w, r)
		})
	}
	owner(roleswire.RouteRoleList, s.list)
	owner(roleswire.RouteRoleCreate, s.create)
	owner(roleswire.RouteRoleGet, s.get)
	owner(roleswire.RouteRoleUpdate, s.update)
	owner(roleswire.RouteRoleDelete, s.archive)
	owner(roleswire.RouteRoleOpen, s.openRoute)
	owner(roleswire.RouteRoleMessage, s.message)
	owner(roleswire.RouteRoleTopology, s.topology)
}

func writeRoleError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, errInvalidRole):
		status = http.StatusBadRequest
	case errors.Is(err, errRoleMissing):
		status = http.StatusNotFound
	case errors.Is(err, errRoleClosed), errors.Is(err, errRoleExists), errors.Is(err, errStaleRevision), errors.Is(err, errSessionPolicy):
		status = http.StatusConflict
	case errors.Is(err, errLockedRoot), errors.Is(err, errReservedRole):
		status = http.StatusForbidden
	case errors.Is(err, errSessionUnavailable):
		status = http.StatusServiceUnavailable
	}
	if status == http.StatusInternalServerError {
		apierr.Write(w, status, err)
		return
	}
	body := apierr.CodeBody(w, status, "", err)
	body["detail"] = err.Error()
	apierr.WriteBody(w, status, body)
}

func readRoleJSON[T any](w http.ResponseWriter, r *http.Request) (*T, bool) {
	const maxBody = 1 << 20
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	var value *T
	err := dec.Decode(&value)
	if err == nil {
		err = dec.Decode(new(json.RawMessage))
		if err == io.EOF && value != nil {
			return value, true
		}
	}
	status := http.StatusBadRequest
	if errors.As(err, new(*http.MaxBytesError)) {
		status = http.StatusRequestEntityTooLarge
	}
	apierr.Write(w, status, errors.New(http.StatusText(status)))
	return nil, false
}

func pathRole(w http.ResponseWriter, r *http.Request) (nodegraphwire.NodeID, bool) {
	scopeID, err := roleswire.ValidateScopeID(r.PathValue("scope"))
	if err != nil {
		writeRoleError(w, errors.Join(errInvalidRole, err))
		return nodegraphwire.NodeID{}, false
	}
	slug, err := roleswire.ValidateRoleSlug(r.PathValue("slug"))
	if err != nil {
		writeRoleError(w, errors.Join(errInvalidRole, err))
		return nodegraphwire.NodeID{}, false
	}
	return roleswire.RoleNodeID(string(scopeID), slug), true
}

func scopeQuery(w http.ResponseWriter, r *http.Request) (roleswire.ScopeKind, roleswire.ScopeID, bool) {
	query := r.URL.Query()
	kind, id := strings.TrimSpace(query.Get("scope_kind")), strings.TrimSpace(query.Get("scope_id"))
	if kind != "" && !nodegraphwire.ValidName(kind) {
		writeRoleError(w, fmt.Errorf("%w: invalid scope kind %q", errInvalidRole, kind))
		return "", "", false
	}
	if id != "" && !nodegraphwire.ValidName(id) {
		writeRoleError(w, fmt.Errorf("%w: invalid scope id %q", errInvalidRole, id))
		return "", "", false
	}
	return roleswire.ScopeKind(kind), roleswire.ScopeID(id), true
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	kind, id, ok := scopeQuery(w, r)
	if !ok {
		return
	}
	records, err := s.ListRolesByScope(r.Context(), kind, id)
	if err != nil {
		writeRoleError(w, err)
		return
	}
	apierr.WriteJSON(w, records)
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readRoleJSON[roleswire.RoleSpec](w, r)
	if !ok {
		return
	}
	spec := normalizeRoleSpec(*body)
	if _, err := roleswire.ValidateScopeID(string(spec.ScopeID)); err != nil {
		writeRoleError(w, errors.Join(errInvalidRole, err))
		return
	}
	if _, err := roleswire.ValidateRoleSlug(spec.Slug); err != nil {
		writeRoleError(w, errors.Join(errInvalidRole, err))
		return
	}
	if isProjectCoordinator(spec) {
		writeRoleError(w, errReservedRole)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	ctx, g := r.Context(), s.host.Graph()
	prev, err := g.GetNode(ctx, roleswire.RoleNodeID(string(spec.ScopeID), spec.Slug))
	if err != nil {
		writeRoleError(w, err)
		return
	}
	if prev != nil {
		writeRoleError(w, errRoleExists)
		return
	}
	spec.LockedRoot = false
	node, err := saveRole(ctx, g, spec, nil, nil)
	s.writeRecord(w, r, node, http.StatusCreated, err)
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRole(w, r)
	if !ok {
		return
	}
	node, err := getRole(r.Context(), s.host.Graph(), id)
	if err != nil {
		writeRoleError(w, err)
		return
	}
	s.writeRecord(w, r, *node, http.StatusOK, nil)
}

func (s *Service) update(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRole(w, r)
	if !ok {
		return
	}
	body, ok := readRoleJSON[struct {
		roleswire.RoleSpec
		ExpectedRevision int64 `json:"expected_revision"`
	}](w, r)
	if !ok {
		return
	}
	spec := normalizeRoleSpec(body.RoleSpec)
	if (spec.ScopeID != "" && string(spec.ScopeID) != string(id.Scope)) ||
		(spec.Slug != "" && spec.Slug != string(id.Entity)) {
		writeRoleError(w, errInvalidRole)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	ctx, g := r.Context(), s.host.Graph()
	prev, err := getRole(ctx, g, id)
	if err != nil {
		writeRoleError(w, err)
		return
	}
	if body.ExpectedRevision > 0 && prev.Revision != body.ExpectedRevision {
		writeRoleError(w, fmt.Errorf("%w: expected %d, current revision is %d", errStaleRevision, body.ExpectedRevision, prev.Revision))
		return
	}
	current, err := decodeRole(*prev)
	if err != nil {
		writeRoleError(w, err)
		return
	}
	spec.ScopeKind = cmp.Or(spec.ScopeKind, current.ScopeKind)
	spec.ScopeID, spec.Slug = roleswire.ScopeID(id.Scope), string(id.Entity)
	spec.LockedRoot = current.LockedRoot
	if spec.LockedRoot || isProjectCoordinator(current.RoleSpec) {
		if spec.Status == roleswire.RoleStatusArchived || current.Status == roleswire.RoleStatusArchived {
			writeRoleError(w, fmt.Errorf("%w: only the scope owner can retire this role", errLockedRoot))
			return
		}
		if spec.ReportsTo != "" && spec.ReportsTo != current.ReportsTo {
			writeRoleError(w, fmt.Errorf("%w: the reporting anchor cannot change", errLockedRoot))
			return
		}
		spec.ReportsTo = current.ReportsTo
	}
	if err := roleswire.ValidateRoleWorkspace(spec); err != nil {
		writeRoleError(w, fmt.Errorf("%w: %s", errInvalidRole, err))
		return
	}
	var undo func(context.Context) error
	node, err := saveRole(ctx, g, spec, prev, func() error {
		var syncErr error
		undo, syncErr = s.syncBindingPolicy(ctx, g, id, spec)
		return syncErr
	})
	if err != nil && node.ID.IsZero() && undo != nil {
		if undoErr := undo(ctx); undoErr != nil {
			err = errors.Join(err, fmt.Errorf("restore the previous bound session policy: %w", undoErr))
		}
	}
	s.writeRecord(w, r, node, http.StatusOK, err)
}

func (s *Service) archive(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRole(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	ctx, g := r.Context(), s.host.Graph()
	node, err := getRole(ctx, g, id)
	if err != nil {
		writeRoleError(w, err)
		return
	}
	current, err := decodeRole(*node)
	if err != nil {
		writeRoleError(w, err)
		return
	}
	if current.LockedRoot || isProjectCoordinator(current.RoleSpec) {
		writeRoleError(w, fmt.Errorf("%w: only the scope owner can retire this role", errLockedRoot))
		return
	}
	out, err := s.archiveRole(ctx, g, *node)
	s.writeRecord(w, r, out, http.StatusOK, err)
}

func (s *Service) openRoute(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRole(w, r)
	if !ok {
		return
	}
	record, err := s.open(r.Context(), id)
	if err != nil {
		writeRoleError(w, err)
		return
	}
	apierr.WriteJSON(w, record)
}

func (s *Service) message(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRole(w, r)
	if !ok {
		return
	}
	body, ok := readRoleJSON[struct {
		Text string `json:"text"`
	}](w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeRoleError(w, errInvalidRole)
		return
	}
	ctx := r.Context()
	record, err := s.open(ctx, id)
	if err == nil {
		err = s.host.SendRoleMessage(ctx, string(record.BoundMachineID), string(record.BoundSessionID), body.Text)
	}
	if err != nil {
		writeRoleError(w, err)
		return
	}
	apierr.WriteJSON(w, record)
}

func (s *Service) writeRecord(w http.ResponseWriter, r *http.Request, node nodegraphwire.Node, status int, err error) {
	if err != nil {
		writeRoleError(w, err)
		return
	}
	record, err := s.record(r.Context(), node)
	if err != nil {
		writeRoleError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	apierr.WriteJSON(w, record)
}

type topologyEdge struct {
	nodegraphwire.Connection
	Src string `json:"src"`
	Dst string `json:"dst"`
}

func (s *Service) topology(w http.ResponseWriter, r *http.Request) {
	kind, id, ok := scopeQuery(w, r)
	if !ok {
		return
	}
	ctx, g := r.Context(), s.host.Graph()
	roles, err := s.ListRolesByScope(ctx, kind, id)
	if err != nil {
		writeRoleError(w, err)
		return
	}
	nodes, err := scopedNodes(ctx, g, roleswire.NodeKindOrgSpace, kind, id)
	if err != nil {
		writeRoleError(w, err)
		return
	}
	spaces := make([]spaceRecord, 0, len(nodes))
	inScope := make(map[string]bool, len(nodes)+len(roles))
	for _, role := range roles {
		inScope[string(role.ID)] = true
	}
	for _, node := range nodes {
		space := spaceRecord{ID: roleswire.SpaceID(node.ID.String())}
		if err := json.Unmarshal(node.Meta, &space.OrgSpaceSpec); err != nil {
			writeRoleError(w, err)
			return
		}
		inScope[node.ID.String()] = true
		spaces = append(spaces, space)
	}
	edges := make([]topologyEdge, 0)
	for _, kind := range []nodegraphwire.ConnectionKind{
		roleswire.ConnRoleReportsTo, roleswire.ConnRoleInSpace, roleswire.ConnRoleBindsSession, roleswire.ConnSpaceAttachedTo,
	} {
		links, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: kind})
		if err != nil {
			writeRoleError(w, err)
			return
		}
		for _, link := range links {
			if inScope[link.Src.String()] {
				edges = append(edges, topologyEdge{Connection: link, Src: link.Src.String(), Dst: link.Dst.String()})
			}
		}
	}
	slices.SortFunc(edges, func(a, b topologyEdge) int { return cmp.Compare(a.ID, b.ID) })
	apierr.WriteJSON(w, struct {
		Nodes  []roleswire.RoleRecord `json:"nodes"`
		Edges  []topologyEdge         `json:"edges"`
		Spaces []spaceRecord          `json:"spaces"`
	}{Nodes: roles, Edges: edges, Spaces: spaces})
}
