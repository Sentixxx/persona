package capbridge

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
)

const layoutVersion = 1

type workspaceManifest struct {
	Version    int                         `json:"version"`
	Revision   uint64                      `json:"revision"`
	DefaultTab string                      `json:"default_tab"`
	Tabs       []workspaceTab              `json:"tabs"`
	Routes     map[string][]workspaceBlock `json:"routes"`
}

type workspaceTab struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Path    string `json:"path"`
	Enabled bool   `json:"enabled"`
	Order   int    `json:"order"`
}

type workspaceBlock struct {
	Key     string   `json:"key"`
	Title   string   `json:"title"`
	Source  string   `json:"source"`
	Topics  []string `json:"topics"`
	Enabled bool     `json:"enabled"`
	Order   int      `json:"order"`
}

var workspaceTabs = []workspaceTab{
	{Key: "home", Title: "home", Path: "/w/home", Enabled: true, Order: 10},
	{Key: "session_trees", Title: "trees", Path: "/w/session_trees", Enabled: true, Order: 20},
	{Key: "exec_pools", Title: "pools", Path: "/w/exec_pools", Enabled: true, Order: 30},
}

func defaultLayout() workspaceManifest {
	block := func(key, title, topic string, order int) workspaceBlock {
		return workspaceBlock{Key: key, Title: title, Source: api + "/ui/" + key,
			Topics: []string{topic}, Enabled: true, Order: order}
	}
	return workspaceManifest{
		Version: layoutVersion, Revision: 1, DefaultTab: "home", Tabs: slices.Clone(workspaceTabs),
		Routes: map[string][]workspaceBlock{
			"home":          {block("pools-strip", "pools", poolsChanged, 10), block("decisions-queue", "decisions", treeChanged, 20)},
			"session_trees": {block("tree-page", "trees", treeChanged, 10)},
			"exec_pools":    {block("pools-page", "pools", poolsChanged, 10)},
		},
	}
}

type layoutItem struct {
	Key     string `json:"key"`
	Enabled *bool  `json:"enabled"`
	Order   *int   `json:"order"`
}

type layoutUpdate struct {
	Version  int                     `json:"version"`
	Revision *uint64                 `json:"revision"`
	Tabs     []layoutItem            `json:"tabs"`
	Routes   map[string][]layoutItem `json:"routes"`
}

var errLayout = errors.New("invalid workspace layout")
var errRevision = errors.New("workspace layout revision conflict")

func applyItems[T any](items []T, updates []layoutItem, fields func(*T) (string, *int, *bool)) ([]T, error) {
	items = slices.Clone(items)
	seen := make(map[string]bool, len(updates))
	for _, u := range updates {
		index := slices.IndexFunc(items, func(item T) bool {
			key, _, _ := fields(&item)
			return key == u.Key
		})
		if index < 0 || seen[u.Key] || u.Order != nil && *u.Order < 0 {
			return nil, errLayout
		}
		seen[u.Key] = true
		_, order, enabled := fields(&items[index])
		if u.Order != nil {
			*order = *u.Order
		}
		if u.Enabled != nil {
			*enabled = *u.Enabled
		}
	}
	slices.SortFunc(items, func(a, b T) int {
		ka, oa, _ := fields(&a)
		kb, ob, _ := fields(&b)
		return cmp.Or(cmp.Compare(*oa, *ob), cmp.Compare(ka, kb))
	})
	return items, nil
}

func (m workspaceManifest) apply(update layoutUpdate) (workspaceManifest, error) {
	if update.Version != 0 && update.Version != layoutVersion {
		return m, errLayout
	}
	tabs, err := applyItems(m.Tabs, update.Tabs, func(t *workspaceTab) (string, *int, *bool) {
		return t.Key, &t.Order, &t.Enabled
	})
	if err != nil {
		return m, err
	}
	for _, t := range tabs {
		if t.Key == m.DefaultTab && !t.Enabled {
			return m, errLayout
		}
	}
	routes := make(map[string][]workspaceBlock, len(m.Routes))
	for route, blocks := range m.Routes {
		routes[route] = blocks
	}
	for route, updates := range update.Routes {
		blocks, ok := m.Routes[route]
		if !ok {
			return m, errLayout
		}
		routes[route], err = applyItems(blocks, updates, func(b *workspaceBlock) (string, *int, *bool) {
			return b.Key, &b.Order, &b.Enabled
		})
		if err != nil {
			return m, err
		}
	}
	m.Tabs, m.Routes = tabs, routes
	return m, nil
}

func (m workspaceManifest) localized(lang i18n.Lang) workspaceManifest {
	m.Tabs = slices.Clone(m.Tabs)
	for i := range m.Tabs {
		m.Tabs[i].Title = label(lang, m.Tabs[i].Title)
	}
	routes := make(map[string][]workspaceBlock, len(m.Routes))
	for route, blocks := range m.Routes {
		blocks = slices.Clone(blocks)
		for i := range blocks {
			blocks[i].Title = label(lang, blocks[i].Title)
		}
		routes[route] = blocks
	}
	m.Routes = routes
	return m
}

type layoutStore struct {
	mu      sync.Mutex
	path    string
	current workspaceManifest
}

func openLayout(path string) (*layoutStore, error) {
	s := &layoutStore{path: path, current: defaultLayout()}
	if path == "" {
		return s, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open workspace layout: %w", err)
	}
	defer f.Close()
	const limit = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read workspace layout: %w", err)
	}
	var saved layoutUpdate
	if len(raw) > limit || json.Unmarshal(raw, &saved) != nil || saved.Version != layoutVersion ||
		saved.Revision == nil || *saved.Revision == 0 {
		return nil, errLayout
	}
	s.current, err = s.current.apply(saved)
	s.current.Revision = *saved.Revision
	return s, err
}

func (s *layoutStore) read() workspaceManifest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (s *layoutStore) update(u layoutUpdate) (workspaceManifest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u.Revision != nil && *u.Revision != s.current.Revision {
		return s.current, errRevision
	}
	next, err := s.current.apply(u)
	if err != nil {
		return s.current, err
	}
	next.Revision++
	if s.path != "" {
		if err := writeLayout(s.path, next); err != nil {
			return s.current, err
		}
	}
	s.current = next
	return s.current, nil
}

func writeLayout(path string, layout workspaceManifest) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".workspace-layout-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(layout)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (b *bridge) manifest(w http.ResponseWriter, r *http.Request) {
	apierr.WriteJSON(w, b.layout.read().localized(i18n.From(r.Context())))
}

func (b *bridge) updateLayout(w http.ResponseWriter, r *http.Request) {
	var update *layoutUpdate
	if !decode(w, r, &update) {
		return
	}
	if update == nil {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_layout", i18n.Err("cap-workspace.invalid_layout"))
		return
	}
	m, err := b.layout.update(*update)
	switch {
	case err == nil:
		b.changed(workspaceChanged, map[string]uint64{"revision": m.Revision})
		apierr.WriteJSON(w, m.localized(i18n.From(r.Context())))
	case errors.Is(err, errRevision):
		apierr.WriteCode(w, http.StatusConflict, "revision_conflict", i18n.Err("cap-workspace.revision_conflict"))
	case errors.Is(err, errLayout):
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_layout", i18n.Err("cap-workspace.invalid_layout"))
	default:
		apierr.WriteCode(w, http.StatusInternalServerError, "layout_save_failed", i18n.Err("cap-workspace.layout_save_failed"))
	}
}
