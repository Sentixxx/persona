package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/proto"
)

// Middle-layer path-level filter for Assistant live context and non-supervised agent wakeups.
// Unlike hidden_agent_dirs.go (which removes sessions from Agents/Sidebar), this filter keeps
// every session observable in the Sidebar and Sessions views while controlling which top-level
// sessions enter the Assistant live snapshot (context.go:snapshotAgents) and non-supervised
// wakeup/relay routes (agents_reply.go, session_tree_runtime.go).
//
// Assistant conversations and actively supervised Todo tasks (directorySessionSupervised) are
// always exempt so delegated work is never severed.

const (
	contextDirFilterKey   = "assistant.context_dir_filter"
	contextDirFilterRoute = "/api/v1/assistant/context-filter"

	ContextDirModeWhitelist = "whitelist"
	ContextDirModeAll       = "all"

	ContextDirActionInclude = "include"
	ContextDirActionExclude = "exclude"

	contextDirMachineAll = "*"
	maxContextDirRules   = 200
)

// ContextDirRule matches session working directories on one machine or globally ("*") using
// the same path/glob pattern syntax as hidden_agent_dirs.go (proto.DirPatternMatchedOn).
type ContextDirRule struct {
	MachineID string `json:"machine_id"`
	Pattern   string `json:"pattern"`
	Action    string `json:"action"`
	Enabled   bool   `json:"enabled"`
}

// ContextDirFilter is the persisted policy for assistant.context_dir_filter.
// When Configured is false (or Mode is ""), the filter is inactive and passes through all
// sessions so fresh installs and existing tests keep their behavior unchanged.
type ContextDirFilter struct {
	Configured bool             `json:"configured"`
	Mode       string           `json:"mode"`
	Rules      []ContextDirRule `json:"rules"`
}

type contextDirFilterBook struct {
	writeMu sync.Mutex
	mu      sync.RWMutex
	loaded  bool
	gen     uint64
	stored  ContextDirFilter
}

func cloneContextDirFilter(cfg ContextDirFilter) ContextDirFilter {
	out := cfg
	if len(cfg.Rules) > 0 {
		out.Rules = append([]ContextDirRule(nil), cfg.Rules...)
	} else {
		out.Rules = []ContextDirRule{}
	}
	return out
}

func (s *Service) invalidateContextDirFilter() {
	if s.store() == nil {
		return
	}
	s.contextFilter.mu.Lock()
	s.contextFilter.loaded = false
	s.contextFilter.gen++
	s.contextFilter.mu.Unlock()
}

// contextDirFilter reads the persisted context directory filter, caching it in memory.
// A missing setting or read error fails open (unconfigured pass-through).
func (s *Service) contextDirFilter(ctx context.Context) ContextDirFilter {
	s.contextFilter.mu.RLock()
	if s.contextFilter.loaded {
		out := cloneContextDirFilter(s.contextFilter.stored)
		s.contextFilter.mu.RUnlock()
		return out
	}
	readGen := s.contextFilter.gen
	s.contextFilter.mu.RUnlock()

	st := s.store()
	if st == nil {
		return ContextDirFilter{Rules: []ContextDirRule{}}
	}
	var raw ContextDirFilter
	found, err := st.Setting(ctx, contextDirFilterKey, &raw)
	if err != nil {
		s.logf("assistant: context dir filter read: %v", err)
		return ContextDirFilter{Rules: []ContextDirRule{}}
	}
	if !found {
		raw = ContextDirFilter{Rules: []ContextDirRule{}}
	} else {
		raw.Configured = raw.Mode != ""
		if raw.Rules == nil {
			raw.Rules = []ContextDirRule{}
		}
	}
	s.contextFilter.mu.Lock()
	if s.contextFilter.gen == readGen {
		s.contextFilter.stored = cloneContextDirFilter(raw)
		s.contextFilter.loaded = true
	} else {
		raw = cloneContextDirFilter(s.contextFilter.stored)
	}
	s.contextFilter.mu.Unlock()
	return cloneContextDirFilter(raw)
}

func cleanContextDirFilter(in ContextDirFilter) (ContextDirFilter, error) {
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	switch mode {
	case "", ContextDirModeWhitelist, ContextDirModeAll:
	default:
		return ContextDirFilter{}, fmt.Errorf("mode must be %q, %q, or empty, not %q", ContextDirModeWhitelist, ContextDirModeAll, in.Mode)
	}
	if len(in.Rules) > maxContextDirRules {
		return ContextDirFilter{}, fmt.Errorf("at most %d context filter rules are allowed", maxContextDirRules)
	}
	if mode == "" && len(in.Rules) > 0 {
		return ContextDirFilter{}, fmt.Errorf("mode must be %q or %q when rules are provided", ContextDirModeWhitelist, ContextDirModeAll)
	}
	rules := make([]ContextDirRule, 0, len(in.Rules))
	seen := make(map[[2]string]bool, len(in.Rules))
	for _, r := range in.Rules {
		machine := strings.TrimSpace(r.MachineID)
		if machine == "" {
			machine = contextDirMachineAll
		}
		if strings.ContainsAny(machine, " \t\r\n") {
			return ContextDirFilter{}, fmt.Errorf("invalid machine_id %q", r.MachineID)
		}
		pattern, ok := proto.CleanDirPattern(r.Pattern)
		if !ok || !proto.ValidDirPattern(pattern) {
			return ContextDirFilter{}, fmt.Errorf("invalid pattern %q: use a path or glob starting with / or ~/, or a folder name glob starting with *", r.Pattern)
		}
		action := strings.ToLower(strings.TrimSpace(r.Action))
		if action != ContextDirActionInclude && action != ContextDirActionExclude {
			return ContextDirFilter{}, fmt.Errorf("rule action must be %q or %q, not %q", ContextDirActionInclude, ContextDirActionExclude, r.Action)
		}
		key := [2]string{machine, pattern}
		if seen[key] {
			return ContextDirFilter{}, fmt.Errorf("duplicate rule for %s:%s", machine, pattern)
		}
		seen[key] = true
		rules = append(rules, ContextDirRule{
			MachineID: machine,
			Pattern:   pattern,
			Action:    action,
			Enabled:   r.Enabled,
		})
	}
	return ContextDirFilter{
		Configured: mode != "",
		Mode:       mode,
		Rules:      rules,
	}, nil
}

// SetContextDirFilter validates, persists, and activates the path-level Assistant context filter.
func (s *Service) SetContextDirFilter(ctx context.Context, in ContextDirFilter) (ContextDirFilter, error) {
	cleaned, err := cleanContextDirFilter(in)
	if err != nil {
		return ContextDirFilter{}, err
	}
	s.contextFilter.writeMu.Lock()
	defer s.contextFilter.writeMu.Unlock()
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, contextDirFilterKey, cleaned); err != nil {
			return ContextDirFilter{}, err
		}
	}
	s.contextFilter.mu.Lock()
	s.contextFilter.stored = cloneContextDirFilter(cleaned)
	s.contextFilter.loaded = true
	s.contextFilter.gen++
	s.contextFilter.mu.Unlock()
	s.snapshotStale()
	return cloneContextDirFilter(cleaned), nil
}

// excludedByContextDirFilter reports whether sess on machine is filtered out of Assistant live
// context and non-supervised wakeups. Assistant conversations and actively supervised Todo tasks
// are always exempt so delegated work is never severed.
func (s *Service) excludedByContextDirFilter(ctx context.Context, machine string, sess proto.Session) bool {
	return s.excludedByContextDirFilterOn(ctx, machine, "", "", sess)
}

func (s *Service) excludedByContextDirFilterOn(ctx context.Context, machine, hintHome, hintHomeReal string, sess proto.Session) bool {
	if sess.Assistant {
		return false
	}
	cfg := s.contextDirFilter(ctx)
	if !cfg.Configured || cfg.Mode == "" {
		return false
	}
	canon := s.canonical(machine)
	m, _ := s.fleetMachine(canon)
	if m.isAssistant(sess) {
		return false
	}
	if sess.SessionID != "" && s.directorySessionSupervised(canon, sess.SessionID) {
		return false
	}
	var includes, excludes []string
	for _, r := range cfg.Rules {
		if !r.Enabled {
			continue
		}
		if r.MachineID != contextDirMachineAll && s.canonical(r.MachineID) != canon {
			continue
		}
		switch r.Action {
		case ContextDirActionInclude:
			includes = append(includes, r.Pattern)
		case ContextDirActionExclude:
			excludes = append(excludes, r.Pattern)
		}
	}
	home, homeReal := m.Home, m.HomeReal
	if home == "" {
		home = hintHome
	}
	if homeReal == "" {
		homeReal = hintHomeReal
	}
	if home == "" && s.agentDirs != nil {
		_, home, _ = s.agentDirs.HiddenAgentDirs(ctx, canon)
	}
	if (home == "" || homeReal == "") && s.hub != nil {
		if d, ok := s.device(ctx, canon); ok {
			if home == "" {
				home = d.Home
			}
			if homeReal == "" {
				homeReal = d.HomeReal
			}
		}
	}
	if len(excludes) > 0 && proto.DirPatternMatchedOn(sess.Cwd, home, homeReal, excludes) != "" {
		return true
	}
	switch cfg.Mode {
	case ContextDirModeAll:
		return false
	case ContextDirModeWhitelist:
		// Empty include falls back to upstream pass-through (after excludes above) for universal compatibility.
		if len(includes) == 0 {
			return false
		}
		return proto.DirPatternMatchedOn(sess.Cwd, home, homeReal, includes) == ""
	default:
		return false
	}
}

func (s *Service) contextDirFilterRoutes() {
	s.handle("GET "+contextDirFilterRoute, func(w http.ResponseWriter, r *http.Request) {
		cfg := s.contextDirFilter(r.Context())
		apierr.WriteJSON(w, map[string]any{
			"configured": cfg.Configured,
			"mode":       cfg.Mode,
			"rules":      cfg.Rules,
			"can_write":  fullRole(r),
		})
	})
	s.handle("PUT "+contextDirFilterRoute, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may change the assistant context filter"))
			return
		}
		var in ContextDirFilter
		if err := decodeBody(w, r, &in, 64<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		saved, err := s.SetContextDirFilter(r.Context(), in)
		if err != nil {
			if _, vErr := cleanContextDirFilter(in); vErr != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{
			"configured": saved.Configured,
			"mode":       saved.Mode,
			"rules":      saved.Rules,
			"can_write":  true,
		})
	})
}
