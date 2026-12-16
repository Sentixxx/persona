package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Team mode (docs/assistant/team-mode.md). The main conversation runs in one of two modes:
//
//   - single_agent (the default): the Persona tab opens Main, the CLI conversation with tools, as before.
//   - team: the Persona tab opens MainFront, a pure-API conversation with no tools. It answers the owner and ends a
//     turn with an optional <persona-control> block of directives; the manager checks them and hands the work to
//     Main (the symbolic route "main", whatever Main is at dispatch time) or to a project's existing leader. Each
//     execution turn's reply comes back to the front as a digest, and a few seconds of digests wake it for a turn.
//
// Main itself never changes: cfg.Main keeps pointing at the CLI conversation, so supervision, cards, channels and
// hand-overs keep working, and switching back to single_agent opens it with its context whole. The front's messages
// live in conversation_items under (MainFrontMachineID, MainFront); teamCall serves its session.* calls itself, so
// neither the hub nor the node knows it is not a runtime's conversation.

const (
	mainModeSingle = "single_agent"
	mainModeTeam   = "team"
	// teamSessionPrefix starts every front conversation's id, so devices.call only looks further for these ids.
	teamSessionPrefix = "team-"
	// teamDelegateTool marks a directive's relay into an execution conversation (sent as written, relayDeliveryText).
	teamDelegateTool = "team_delegate"
	// teamMainRoute is the symbolic route to the main conversation.
	teamMainRoute = "main"
	// teamProjectRoutePrefix starts a project's symbolic route ("project:<id>").
	teamProjectRoutePrefix = "project:"
	// teamMaxAutoHops bounds the front turns digests may start one after another without the owner writing.
	teamMaxAutoHops = 3
)

// teamSettings are team mode's policies (Settings.Team). Each policy is a name in the manager's registry; an unknown
// or empty one is the default (reuse "default-main", harness "off", digest "default").
type teamSettings struct {
	// APIPool names the API pool the front runs on, before the assistant.team use's own pool and model.
	APIPool       string `json:"api_pool,omitempty"`
	ReusePolicy   string `json:"reuse_policy,omitempty"`
	HarnessPolicy string `json:"harness_policy,omitempty"`
	Digest        string `json:"digest,omitempty"`
}

func (c Settings) teamMode() bool { return c.MainMode == mainModeTeam && c.MainFront != "" }

func (c Settings) teamPolicies() teamSettings {
	if c.Team == nil {
		return teamSettings{}
	}
	return *c.Team
}

// teamStore is the database team mode needs: its own tables and the durable history its front's messages live in.
type teamStore interface {
	conversationHistoryStore
	TeamConversation(context.Context, string) (*db.TeamConversation, error)
	MainTeamConversation(context.Context) (*db.TeamConversation, error)
	EnsureMainTeamConversation(context.Context, db.TeamConversation) (*db.TeamConversation, error)
	BeginTeamTurn(context.Context, string, string, bool) (int, error)
	EndTeamTurn(context.Context, string, int) error
	InterruptedTeamTurns(context.Context, []string) (map[string]int, error)
	PutTeamSummary(context.Context, string, string, int) error
	TeamRoutes(context.Context, string) ([]db.TeamRoute, error)
	EnsureTeamRoute(context.Context, db.TeamRoute) (db.TeamRoute, error)
	MarkTeamRouteDigested(context.Context, string, string, string, int) (bool, error)
	ProposeTeamDirective(context.Context, db.TeamDirective) (db.TeamDirective, bool, error)
	MoveTeamDirective(context.Context, string, db.TeamDirectiveUpdate) error
	OpenTeamDirectives(context.Context) ([]db.TeamDirective, error)
	TeamDirectivesOf(context.Context, string, int) ([]db.TeamDirective, error)
}

var _ teamStore = (*db.DB)(nil)

// teamDB is the store when it keeps team mode's tables, nil otherwise (team mode is then unavailable).
func (s *Service) teamDB() teamStore {
	st, _ := s.store().(teamStore)
	return st
}

// teamBook is the front's runtime state: what runs now, what waits, and the history writes it serializes.
type teamBook struct {
	mu sync.Mutex
	// fronts are the front conversation ids known to exist (devices.call's quick check), id → machine.
	fronts map[string]string
	// running is the cancel of each front's running turn; pending marks a front whose new input arrived while it ran.
	running map[string]context.CancelFunc
	// holding are the fronts whose turn this process holds in the database (BeginTeamTurn until EndTeamTurn).
	holding map[string]bool
	pending map[string]string // the trigger of the turn to run next
	// consumed is the last item seq each front's latest turn read (teamContext); 0 is unknown (after a restart).
	consumed map[string]int
	// work counts running turns and digests (tests wait for it).
	work sync.WaitGroup
	// wake is each front's digest batch timer (teamWakeDelay after the first digest of a batch).
	wake map[string]*time.Timer
	// write serializes each front's history appends (seq allocation).
	write map[string]*sync.Mutex
	// registry holds the named policies (team_core.go); built on first use.
	registry *teamRegistry
	// Test seams: the front's model and the project list, instead of the configured ones.
	model        *ai.Client
	projectsList func(context.Context) ([]assistantwire.ProjectRecord, error)
}

// teamProjectList is every project with its live leader.
func (s *Service) teamProjectList(ctx context.Context) ([]assistantwire.ProjectRecord, error) {
	if f := s.team.projectsList; f != nil {
		return f(ctx)
	}
	return s.projects().ListProjects(ctx)
}

func (b *teamBook) writeLock(id string) *sync.Mutex {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.write == nil {
		b.write = map[string]*sync.Mutex{}
	}
	m := b.write[id]
	if m == nil {
		m = &sync.Mutex{}
		b.write[id] = m
	}
	return m
}

func (b *teamBook) noteFront(id, machine string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fronts == nil {
		b.fronts = map[string]string{}
	}
	b.fronts[id] = machine
}

// teamFront is the front conversation sid on machine, or nil when sid is not one (or team mode has no store). A
// front known from settings or an earlier lookup answers without the database.
func (s *Service) teamFront(ctx context.Context, machine, sid string) *db.TeamConversation {
	if !strings.HasPrefix(sid, teamSessionPrefix) {
		return nil
	}
	st := s.teamDB()
	if st == nil {
		return nil
	}
	c, err := st.TeamConversation(ctx, sid)
	if err != nil || c == nil || c.ArchivedAt != nil {
		return nil
	}
	if machine != "" && s.canonical(c.MachineID) != s.canonical(machine) {
		return nil
	}
	s.team.noteFront(c.ID, c.MachineID)
	return c
}

// ---- switching modes ----

// errTeamUnavailable: this manager's database does not keep team mode's tables.
var errTeamUnavailable = errors.New("team mode is not available on this manager")

type mainModeRequest struct {
	Mode string
	Team *teamSettings
}

type mainModeView struct {
	MainMode           string       `json:"main_mode"`
	MainFront          string       `json:"main_front,omitempty"`
	MainFrontMachineID string       `json:"main_front_machine_id,omitempty"`
	Main               string       `json:"main,omitempty"`
	Team               teamSettings `json:"team"`
	ReusePolicies      []string     `json:"reuse_policies"`
	HarnessPolicies    []string     `json:"harness_policies"`
	Digests            []string     `json:"digests"`
}

// putMainMode answers a PUT /api/v1/assistant whose body is only {"main_mode": …} (with "team" optionally): the hub
// relays that route already, so the switch needs nothing of it. handled is false for any other body.
func (s *Service) putMainMode(w http.ResponseWriter, r *http.Request, raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields["main_mode"] == nil {
		return false
	}
	for key := range fields {
		if key != "main_mode" && key != "team" {
			return false
		}
	}
	var in mainModeRequest
	if err := json.Unmarshal(fields["main_mode"], &in.Mode); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return true
	}
	if t := fields["team"]; t != nil {
		in.Team = &teamSettings{}
		if err := json.Unmarshal(t, in.Team); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return true
		}
	}
	cfg, err := s.setMainMode(r.Context(), in)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, errTeamUnavailable) || errors.Is(err, errAssistantSettingsUnread) {
			code = http.StatusServiceUnavailable
		}
		apierr.Write(w, code, err)
		return true
	}
	apierr.WriteJSON(w, s.mainModeView(cfg))
	return true
}

func (s *Service) mainModeView(cfg Settings) mainModeView {
	reg := s.teamRegistry()
	mode := mainModeSingle
	if cfg.teamMode() {
		mode = mainModeTeam
	}
	return mainModeView{MainMode: mode, MainFront: cfg.MainFront, MainFrontMachineID: cfg.MainFrontMachineID, Main: cfg.Main,
		Team: cfg.teamPolicies(), ReusePolicies: reg.reuseNames(), HarnessPolicies: reg.harnessNames(), Digests: reg.digestNames()}
}

// setMainMode switches the main conversation's mode. Team mode makes the front (once; it is kept for later switches)
// and its symbolic route to Main; going back to single_agent only changes the mode. Neither moves data, stops a turn
// or changes who supervises an open task.
func (s *Service) setMainMode(ctx context.Context, in mainModeRequest) (Settings, error) {
	mode := strings.TrimSpace(in.Mode)
	if mode != mainModeSingle && mode != mainModeTeam {
		return Settings{}, i18n.Err("assistant-team.bad_mode", i18n.Args{"mode": mode})
	}
	if in.Team != nil {
		if err := s.teamRegistry().check(*in.Team); err != nil {
			return Settings{}, err
		}
	}
	var front *db.TeamConversation
	if mode == mainModeTeam {
		st := s.teamDB()
		if st == nil {
			return Settings{}, errTeamUnavailable
		}
		cfg := s.settings(ctx)
		machine := s.canonical(cfg.mainRouteMachine())
		if machine == "" {
			return Settings{}, i18n.Err("assistant-team.no_machine")
		}
		var err error
		front, err = st.EnsureMainTeamConversation(ctx, db.TeamConversation{ID: teamSessionPrefix + randomHex(12), MachineID: machine,
			Title: "Persona", APIPool: cfg.teamPolicies().APIPool})
		if err != nil {
			return Settings{}, err
		}
		if _, err := st.EnsureTeamRoute(ctx, db.TeamRoute{ID: "route-" + randomHex(8), Conversation: front.ID, RouteKey: teamMainRoute,
			Kind: "symbolic_main", ExecSession: "@main"}); err != nil {
			return Settings{}, err
		}
		s.team.noteFront(front.ID, front.MachineID)
	}
	cfg, err := s.updateSettings(ctx, func(v *Settings) error {
		v.MainMode = mode
		if front != nil {
			v.MainFront, v.MainFrontMachineID = front.ID, front.MachineID
		}
		if in.Team != nil {
			t := *in.Team
			v.Team = &t
		}
		return nil
	})
	if err != nil {
		return Settings{}, err
	}
	s.settingsChanged(ctx)
	s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{Type: assistantwire.SettingsChangedEventType,
		Manager: assistantwire.ManagerID(s.managerIdentity())})
	s.logf("assistant: main mode is now %s", mode)
	return s.effective(ctx, cfg), nil
}
