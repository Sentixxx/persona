package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	errBadID      = errors.New("invalid identifier")
	errBadPayload = errors.New("invalid payload")
	errNotFound   = errors.New("item not found")
)

var validIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

type IssueStatus string

const (
	StatusOpen       IssueStatus = "open"
	StatusInProgress IssueStatus = "in_progress"
	StatusReview     IssueStatus = "review"
	StatusDone       IssueStatus = "done"
	StatusArchived   IssueStatus = "archived"
)

func parseIssueStatus(s string) (IssueStatus, error) {
	st := IssueStatus(strings.TrimSpace(s))
	if st == "" {
		return StatusOpen, nil
	}
	switch st {
	case StatusOpen, StatusInProgress, StatusReview, StatusDone, StatusArchived:
		return st, nil
	default:
		return "", fmt.Errorf("%w: unsupported issue status %q", errBadPayload, s)
	}
}

type ResourceKind string

const (
	ResourceMR     ResourceKind = "mr"
	ResourceDoc    ResourceKind = "doc"
	ResourceLink   ResourceKind = "link"
	ResourceBranch ResourceKind = "branch"
	ResourceNote   ResourceKind = "note"
)

func parseResourceKind(s string) (ResourceKind, error) {
	k := ResourceKind(strings.TrimSpace(s))
	if k == "" {
		return ResourceLink, nil
	}
	switch k {
	case ResourceMR, ResourceDoc, ResourceLink, ResourceBranch, ResourceNote:
		return k, nil
	default:
		return "", fmt.Errorf("%w: unsupported resource kind %q", errBadPayload, s)
	}
}

type TargetKind string

const (
	TargetProject TargetKind = "project"
	TargetIssue   TargetKind = "issue"
	TargetSession TargetKind = "session"
)

func parseTargetKind(s string) (TargetKind, error) {
	k := TargetKind(strings.TrimSpace(s))
	switch k {
	case TargetProject, TargetIssue, TargetSession:
		return k, nil
	default:
		return "", fmt.Errorf("%w: unsupported target kind %q", errBadPayload, s)
	}
}

type Project struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Repo        string            `json:"repo,omitempty"`
	Zone        string            `json:"zone,omitempty"`
	Machines    []string          `json:"machines,omitempty"`
	MachineDirs map[string]string `json:"machine_dirs,omitempty"`
	DefaultPool string            `json:"default_pool,omitempty"`
	Updated     time.Time         `json:"updated,omitempty"`
}

type Issue struct {
	ID          string      `json:"id"`
	Project     string      `json:"project"`
	Parent      string      `json:"parent,omitempty"`
	Title       string      `json:"title"`
	Description string      `json:"description,omitempty"`
	Status      IssueStatus `json:"status"`
	Pool        string      `json:"pool,omitempty"`
	Labels      []string    `json:"labels,omitempty"`
	Created     time.Time   `json:"created,omitempty"`
	Updated     time.Time   `json:"updated,omitempty"`
}

type SessionLink struct {
	ID         string    `json:"id"`
	Project    string    `json:"project,omitempty"`
	Issue      string    `json:"issue,omitempty"`
	Title      string    `json:"title,omitempty"`
	Machine    string    `json:"machine,omitempty"`
	SessionRef string    `json:"session_ref,omitempty"`
	Pool       string    `json:"pool,omitempty"`
	Runtime    string    `json:"runtime,omitempty"`
	Model      string    `json:"model,omitempty"`
	Cwd        string    `json:"cwd,omitempty"`
	State      string    `json:"state,omitempty"`
	Updated    time.Time `json:"updated,omitempty"`
}

type Resource struct {
	ID         string       `json:"id"`
	TargetKind TargetKind   `json:"target_kind"`
	TargetRef  string       `json:"target_ref"`
	Kind       ResourceKind `json:"kind"`
	Title      string       `json:"title"`
	URL        string       `json:"url,omitempty"`
	Status     string       `json:"status,omitempty"`
	Summary    string       `json:"summary,omitempty"`
	Updated    time.Time    `json:"updated,omitempty"`
}

type BoardSnapshot struct {
	Revision  int64         `json:"revision"`
	Projects  []Project     `json:"projects"`
	Issues    []Issue       `json:"issues"`
	Sessions  []SessionLink `json:"sessions"`
	Resources []Resource    `json:"resources"`
}

type AggregateRequest struct {
	Project       string   `json:"project"`
	SessionIDs    []string `json:"session_ids"`
	IssueID       string   `json:"issue_id,omitempty"`
	NewIssueID    string   `json:"new_issue_id,omitempty"`
	NewIssueTitle string   `json:"new_issue_title,omitempty"`
	Status        string   `json:"status,omitempty"`
}

type Store struct {
	mu   sync.Mutex
	file string
}

func OpenStore(dir string) *Store {
	return &Store{file: filepath.Join(dir, "board.json")}
}

func (s *Store) loadLocked() (BoardSnapshot, error) {
	raw, err := os.ReadFile(s.file)
	if errors.Is(err, os.ErrNotExist) {
		return emptySnapshot(), nil
	}
	if err != nil {
		return BoardSnapshot{}, err
	}
	var snap BoardSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return BoardSnapshot{}, err
	}
	if snap.Projects == nil {
		snap.Projects = []Project{}
	}
	if snap.Issues == nil {
		snap.Issues = []Issue{}
	}
	if snap.Sessions == nil {
		snap.Sessions = []SessionLink{}
	}
	if snap.Resources == nil {
		snap.Resources = []Resource{}
	}
	return snap, nil
}

func (s *Store) saveLocked(snap BoardSnapshot) error {
	sortSnapshot(&snap)
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.file), 0o700); err != nil {
		return err
	}
	tmp := s.file + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.file)
}

func emptySnapshot() BoardSnapshot {
	return BoardSnapshot{
		Projects:  []Project{},
		Issues:    []Issue{},
		Sessions:  []SessionLink{},
		Resources: []Resource{},
	}
}

func sortSnapshot(snap *BoardSnapshot) {
	slices.SortFunc(snap.Projects, func(a, b Project) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(snap.Issues, func(a, b Issue) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(snap.Sessions, func(a, b SessionLink) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(snap.Resources, func(a, b Resource) int { return cmp.Compare(a.ID, b.ID) })
}

func cleanID(raw string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if !validIDPattern.MatchString(id) {
		return "", fmt.Errorf("%w: %q", errBadID, raw)
	}
	return id, nil
}

func cleanStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func (s *Store) Snapshot() (BoardSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, err := s.loadLocked()
	if err != nil {
		return BoardSnapshot{}, err
	}
	sortSnapshot(&snap)
	return snap, nil
}

func (s *Store) UpsertProject(p Project, now time.Time) (Project, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := cleanID(p.ID)
	if err != nil {
		return Project{}, 0, err
	}
	p.ID = id
	p.Name = cmp.Or(strings.TrimSpace(p.Name), id)
	p.Description = strings.TrimSpace(p.Description)
	p.Repo = strings.TrimSpace(p.Repo)
	p.Zone = strings.TrimSpace(p.Zone)
	p.DefaultPool = strings.TrimSpace(p.DefaultPool)
	p.Machines = cleanStrings(p.Machines)
	if len(p.MachineDirs) > 0 {
		dirs := map[string]string{}
		for m, dir := range p.MachineDirs {
			m = strings.TrimSpace(m)
			dir = strings.TrimSpace(dir)
			if m != "" && dir != "" {
				dirs[m] = dir
			}
		}
		if len(dirs) > 0 {
			p.MachineDirs = dirs
		} else {
			p.MachineDirs = nil
		}
	}
	p.Updated = now.UTC()

	snap, err := s.loadLocked()
	if err != nil {
		return Project{}, 0, err
	}
	replaced := false
	for i := range snap.Projects {
		if snap.Projects[i].ID == p.ID {
			snap.Projects[i] = p
			replaced = true
			break
		}
	}
	if !replaced {
		snap.Projects = append(snap.Projects, p)
	}
	snap.Revision++
	if err := s.saveLocked(snap); err != nil {
		return Project{}, 0, err
	}
	return p, snap.Revision, nil
}

func (s *Store) DeleteProject(rawID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := cleanID(rawID)
	if err != nil {
		return 0, err
	}
	snap, err := s.loadLocked()
	if err != nil {
		return 0, err
	}
	found := false
	nextProjects := make([]Project, 0, len(snap.Projects))
	for _, p := range snap.Projects {
		if p.ID == id {
			found = true
			continue
		}
		nextProjects = append(nextProjects, p)
	}
	if !found {
		return 0, errNotFound
	}
	removedIssues := map[string]bool{}
	nextIssues := make([]Issue, 0, len(snap.Issues))
	for _, iss := range snap.Issues {
		if iss.Project == id {
			removedIssues[iss.ID] = true
			continue
		}
		nextIssues = append(nextIssues, iss)
	}
	removedSessions := map[string]bool{}
	nextSessions := make([]SessionLink, 0, len(snap.Sessions))
	for _, sess := range snap.Sessions {
		if sess.Project == id {
			removedSessions[sess.ID] = true
			continue
		}
		nextSessions = append(nextSessions, sess)
	}
	nextResources := make([]Resource, 0, len(snap.Resources))
	for _, r := range snap.Resources {
		if (r.TargetKind == TargetProject && r.TargetRef == id) ||
			(r.TargetKind == TargetIssue && removedIssues[r.TargetRef]) ||
			(r.TargetKind == TargetSession && removedSessions[r.TargetRef]) {
			continue
		}
		nextResources = append(nextResources, r)
	}
	snap.Projects = nextProjects
	snap.Issues = nextIssues
	snap.Sessions = nextSessions
	snap.Resources = nextResources
	snap.Revision++
	if err := s.saveLocked(snap); err != nil {
		return 0, err
	}
	return snap.Revision, nil
}

func (s *Store) UpsertIssue(iss Issue, now time.Time) (Issue, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := cleanID(iss.ID)
	if err != nil {
		return Issue{}, 0, err
	}
	projID, err := cleanID(iss.Project)
	if err != nil {
		return Issue{}, 0, fmt.Errorf("%w: project required", errBadPayload)
	}
	st, err := parseIssueStatus(string(iss.Status))
	if err != nil {
		return Issue{}, 0, err
	}
	title := strings.TrimSpace(iss.Title)
	if title == "" {
		return Issue{}, 0, fmt.Errorf("%w: title required", errBadPayload)
	}
	iss.ID = id
	iss.Project = projID
	iss.Parent = strings.ToLower(strings.TrimSpace(iss.Parent))
	if iss.Parent == iss.ID {
		return Issue{}, 0, fmt.Errorf("%w: issue cannot be its own parent", errBadPayload)
	}
	iss.Title = title
	iss.Description = strings.TrimSpace(iss.Description)
	iss.Status = st
	iss.Pool = strings.TrimSpace(iss.Pool)
	iss.Labels = cleanStrings(iss.Labels)
	iss.Updated = now.UTC()

	snap, err := s.loadLocked()
	if err != nil {
		return Issue{}, 0, err
	}
	if !slices.ContainsFunc(snap.Projects, func(p Project) bool { return p.ID == projID }) {
		return Issue{}, 0, fmt.Errorf("%w: unknown project %q", errBadPayload, projID)
	}
	if iss.Parent != "" && !slices.ContainsFunc(snap.Issues, func(x Issue) bool { return x.ID == iss.Parent && x.Project == projID }) {
		return Issue{}, 0, fmt.Errorf("%w: unknown parent issue %q", errBadPayload, iss.Parent)
	}
	replaced := false
	for i := range snap.Issues {
		if snap.Issues[i].ID == iss.ID {
			if snap.Issues[i].Created.IsZero() {
				iss.Created = now.UTC()
			} else {
				iss.Created = snap.Issues[i].Created
			}
			snap.Issues[i] = iss
			replaced = true
			break
		}
	}
	if !replaced {
		iss.Created = now.UTC()
		snap.Issues = append(snap.Issues, iss)
	}
	snap.Revision++
	if err := s.saveLocked(snap); err != nil {
		return Issue{}, 0, err
	}
	return iss, snap.Revision, nil
}

// DeleteIssue removes the issue while detaching its sessions back to direct-under-Project and lifting child issues.
func (s *Store) DeleteIssue(rawID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := cleanID(rawID)
	if err != nil {
		return 0, err
	}
	snap, err := s.loadLocked()
	if err != nil {
		return 0, err
	}
	found := false
	var parentOfDeleted string
	nextIssues := make([]Issue, 0, len(snap.Issues))
	for _, iss := range snap.Issues {
		if iss.ID == id {
			found = true
			parentOfDeleted = iss.Parent
			continue
		}
		nextIssues = append(nextIssues, iss)
	}
	if !found {
		return 0, errNotFound
	}
	for i := range nextIssues {
		if nextIssues[i].Parent == id {
			nextIssues[i].Parent = parentOfDeleted
		}
	}
	for i := range snap.Sessions {
		if snap.Sessions[i].Issue == id {
			snap.Sessions[i].Issue = ""
		}
	}
	nextResources := make([]Resource, 0, len(snap.Resources))
	for _, r := range snap.Resources {
		if r.TargetKind == TargetIssue && r.TargetRef == id {
			continue
		}
		nextResources = append(nextResources, r)
	}
	snap.Issues = nextIssues
	snap.Resources = nextResources
	snap.Revision++
	if err := s.saveLocked(snap); err != nil {
		return 0, err
	}
	return snap.Revision, nil
}

func (s *Store) UpsertSession(sess SessionLink, now time.Time) (SessionLink, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := cleanID(sess.ID)
	if err != nil {
		return SessionLink{}, 0, err
	}
	sess.ID = id
	sess.Project = strings.ToLower(strings.TrimSpace(sess.Project))
	sess.Issue = strings.ToLower(strings.TrimSpace(sess.Issue))
	sess.Title = strings.TrimSpace(sess.Title)
	sess.Machine = strings.TrimSpace(sess.Machine)
	sess.SessionRef = strings.TrimSpace(sess.SessionRef)
	sess.Pool = strings.TrimSpace(sess.Pool)
	sess.Runtime = strings.TrimSpace(sess.Runtime)
	sess.Model = strings.TrimSpace(sess.Model)
	sess.Cwd = strings.TrimSpace(sess.Cwd)
	sess.State = strings.TrimSpace(sess.State)
	sess.Updated = now.UTC()

	snap, err := s.loadLocked()
	if err != nil {
		return SessionLink{}, 0, err
	}
	if sess.Issue != "" {
		var issueProj string
		for _, iss := range snap.Issues {
			if iss.ID == sess.Issue {
				issueProj = iss.Project
				break
			}
		}
		if issueProj == "" {
			return SessionLink{}, 0, fmt.Errorf("%w: unknown issue %q", errBadPayload, sess.Issue)
		}
		if sess.Project == "" {
			sess.Project = issueProj
		} else if sess.Project != issueProj {
			return SessionLink{}, 0, fmt.Errorf("%w: issue %q belongs to project %q", errBadPayload, sess.Issue, issueProj)
		}
	}
	if sess.Project != "" && !slices.ContainsFunc(snap.Projects, func(p Project) bool { return p.ID == sess.Project }) {
		return SessionLink{}, 0, fmt.Errorf("%w: unknown project %q", errBadPayload, sess.Project)
	}
	replaced := false
	for i := range snap.Sessions {
		if snap.Sessions[i].ID == sess.ID {
			snap.Sessions[i] = sess
			replaced = true
			break
		}
	}
	if !replaced {
		snap.Sessions = append(snap.Sessions, sess)
	}
	snap.Revision++
	if err := s.saveLocked(snap); err != nil {
		return SessionLink{}, 0, err
	}
	return sess, snap.Revision, nil
}

func (s *Store) DeleteSession(rawID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := cleanID(rawID)
	if err != nil {
		return 0, err
	}
	snap, err := s.loadLocked()
	if err != nil {
		return 0, err
	}
	found := false
	nextSessions := make([]SessionLink, 0, len(snap.Sessions))
	for _, sess := range snap.Sessions {
		if sess.ID == id {
			found = true
			continue
		}
		nextSessions = append(nextSessions, sess)
	}
	if !found {
		return 0, errNotFound
	}
	nextResources := make([]Resource, 0, len(snap.Resources))
	for _, r := range snap.Resources {
		if r.TargetKind == TargetSession && r.TargetRef == id {
			continue
		}
		nextResources = append(nextResources, r)
	}
	snap.Sessions = nextSessions
	snap.Resources = nextResources
	snap.Revision++
	if err := s.saveLocked(snap); err != nil {
		return 0, err
	}
	return snap.Revision, nil
}

// AggregateSessions packs one or more selected sessions into an existing or newly created Issue in one atomic write.
func (s *Store) AggregateSessions(req AggregateRequest, now time.Time) (Issue, []SessionLink, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	projID, err := cleanID(req.Project)
	if err != nil {
		return Issue{}, nil, 0, fmt.Errorf("%w: project required", errBadPayload)
	}
	sessionIDs := cleanStrings(req.SessionIDs)
	if len(sessionIDs) == 0 {
		return Issue{}, nil, 0, fmt.Errorf("%w: at least one session_id required", errBadPayload)
	}
	snap, err := s.loadLocked()
	if err != nil {
		return Issue{}, nil, 0, err
	}
	if !slices.ContainsFunc(snap.Projects, func(p Project) bool { return p.ID == projID }) {
		return Issue{}, nil, 0, fmt.Errorf("%w: unknown project %q", errBadPayload, projID)
	}

	var targetIssue Issue
	if rawTarget := strings.TrimSpace(req.IssueID); rawTarget != "" {
		tid, err := cleanID(rawTarget)
		if err != nil {
			return Issue{}, nil, 0, err
		}
		found := false
		for _, iss := range snap.Issues {
			if iss.ID == tid && iss.Project == projID {
				targetIssue = iss
				found = true
				break
			}
		}
		if !found {
			return Issue{}, nil, 0, fmt.Errorf("%w: unknown issue %q in project %q", errBadPayload, tid, projID)
		}
	} else {
		title := strings.TrimSpace(req.NewIssueTitle)
		if title == "" {
			return Issue{}, nil, 0, fmt.Errorf("%w: issue_id or new_issue_title required", errBadPayload)
		}
		st, err := parseIssueStatus(req.Status)
		if err != nil {
			return Issue{}, nil, 0, err
		}
		rawNewID := strings.TrimSpace(req.NewIssueID)
		if rawNewID == "" {
			rawNewID = slugID(title, "iss", now)
		}
		nid, err := cleanID(rawNewID)
		if err != nil {
			return Issue{}, nil, 0, err
		}
		targetIssue = Issue{
			ID:      nid,
			Project: projID,
			Title:   title,
			Status:  st,
			Created: now.UTC(),
			Updated: now.UTC(),
		}
		snap.Issues = append(snap.Issues, targetIssue)
	}

	wanted := map[string]bool{}
	for _, sid := range sessionIDs {
		wanted[strings.ToLower(sid)] = true
	}
	var updated []SessionLink
	for i := range snap.Sessions {
		if wanted[snap.Sessions[i].ID] {
			snap.Sessions[i].Project = projID
			snap.Sessions[i].Issue = targetIssue.ID
			snap.Sessions[i].Updated = now.UTC()
			updated = append(updated, snap.Sessions[i])
		}
	}
	if len(updated) == 0 {
		return Issue{}, nil, 0, fmt.Errorf("%w: none of the requested sessions exist", errNotFound)
	}
	snap.Revision++
	if err := s.saveLocked(snap); err != nil {
		return Issue{}, nil, 0, err
	}
	return targetIssue, updated, snap.Revision, nil
}

func (s *Store) UpsertResource(r Resource, now time.Time) (Resource, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := cleanID(r.ID)
	if err != nil {
		return Resource{}, 0, err
	}
	tk, err := parseTargetKind(string(r.TargetKind))
	if err != nil {
		return Resource{}, 0, err
	}
	rk, err := parseResourceKind(string(r.Kind))
	if err != nil {
		return Resource{}, 0, err
	}
	ref, err := cleanID(r.TargetRef)
	if err != nil {
		return Resource{}, 0, fmt.Errorf("%w: target_ref required", errBadPayload)
	}
	title := strings.TrimSpace(r.Title)
	if title == "" {
		return Resource{}, 0, fmt.Errorf("%w: title required", errBadPayload)
	}
	r.ID = id
	r.TargetKind = tk
	r.TargetRef = ref
	r.Kind = rk
	r.Title = title
	r.URL = strings.TrimSpace(r.URL)
	r.Status = strings.TrimSpace(r.Status)
	r.Summary = strings.TrimSpace(r.Summary)
	r.Updated = now.UTC()

	snap, err := s.loadLocked()
	if err != nil {
		return Resource{}, 0, err
	}
	exists := false
	switch tk {
	case TargetProject:
		exists = slices.ContainsFunc(snap.Projects, func(p Project) bool { return p.ID == ref })
	case TargetIssue:
		exists = slices.ContainsFunc(snap.Issues, func(i Issue) bool { return i.ID == ref })
	case TargetSession:
		exists = slices.ContainsFunc(snap.Sessions, func(s SessionLink) bool { return s.ID == ref })
	}
	if !exists {
		return Resource{}, 0, fmt.Errorf("%w: unknown %s target %q", errBadPayload, tk, ref)
	}
	replaced := false
	for i := range snap.Resources {
		if snap.Resources[i].ID == r.ID {
			snap.Resources[i] = r
			replaced = true
			break
		}
	}
	if !replaced {
		snap.Resources = append(snap.Resources, r)
	}
	snap.Revision++
	if err := s.saveLocked(snap); err != nil {
		return Resource{}, 0, err
	}
	return r, snap.Revision, nil
}

func (s *Store) DeleteResource(rawID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := cleanID(rawID)
	if err != nil {
		return 0, err
	}
	snap, err := s.loadLocked()
	if err != nil {
		return 0, err
	}
	found := false
	next := make([]Resource, 0, len(snap.Resources))
	for _, r := range snap.Resources {
		if r.ID == id {
			found = true
			continue
		}
		next = append(next, r)
	}
	if !found {
		return 0, errNotFound
	}
	snap.Resources = next
	snap.Revision++
	if err := s.saveLocked(snap); err != nil {
		return 0, err
	}
	return snap.Revision, nil
}

func slugID(text, prefix string, now time.Time) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(text)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
		if b.Len() >= 28 {
			break
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return fmt.Sprintf("%s-%x", prefix, now.UnixNano()&0xfffff)
	}
	return s
}
