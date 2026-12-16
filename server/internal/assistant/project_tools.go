package assistant

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	projectListTool   = "project_list"
	projectCreateTool = "project_create"
	projectUpdateTool = "project_update"

	projectStreamListTool, projectStreamCreateTool, projectStreamUpdateTool = projects.StreamListTool, projects.StreamCreateTool, projects.StreamUpdateTool
)

var projectToolNames = append([]string{projectListTool, projectCreateTool, projectUpdateTool}, projects.StreamToolNames...)

func isProjectTool(name string) bool {
	return name == projectListTool || name == projectCreateTool || name == projectUpdateTool || projects.IsStreamTool(name)
}

// toolTodoStream applies a to-do tool's project_stream_id (directions are the main assistant's and leaders' to file).
func (s *Service) toolTodoStream(ctx context.Context, machine, self, id string, raw json.RawMessage) error {
	if raw != nil && !s.projectToolCaller(ctx, machine, self) {
		return errors.New("only the main assistant and active project leaders can set project_stream_id")
	} else if _, err := s.projects().SetTodoStreamArg(ctx, id, raw); err != nil {
		return errors.New(i18n.Localize(err, s.lang(ctx)))
	}
	return nil
}

// projectToolCaller allows the main assistant and active internal project/direction leaders.
// Workers, guests, rooms, outward readers, background supervisors, ordinary side chats, and
// outside/reporting directions are denied.
func (s *Service) projectToolCaller(ctx context.Context, machine, session string) bool {
	if session == "" {
		return false
	}
	if s.isRoom(session) || isOutwardReader(ctx) {
		return false
	}
	if _, guest, err := s.guestOf(ctx, machine, session); err != nil || guest {
		return false
	}
	if s.isMain(ctx, session) {
		return true
	}
	if s.isLeader(ctx, session) {
		d, _, loaded := s.directionSnapshot(ctx, s.supervisorID(session))
		return loaded && d.Outside == nil
	}
	return false
}

func (s *Service) projectTools(ctx context.Context, machine, session string) []proto.Tool {
	if !s.projectToolCaller(ctx, machine, session) {
		return nil
	}
	return localizedMCPTools(toolsNamed(projectToolNames), s.toolLanguage(ctx))
}

func (s *Service) toolProject(ctx context.Context, call ToolCall, raw json.RawMessage) proto.ToolResult {
	if !s.projectToolCaller(ctx, call.MachineID, call.SessionID) {
		return proto.TextResult("Only the main assistant and active project leaders can manage Persona projects.", true)
	}
	var out string
	var err error
	switch call.Name {
	case projectListTool:
		out, err = s.toolProjectList(ctx, raw)
	case projectCreateTool:
		out, err = s.toolProjectCreate(ctx, call, raw)
	case projectUpdateTool:
		out, err = s.toolProjectUpdate(ctx, call, raw)
	case projects.StreamCreateTool, projects.StreamUpdateTool:
		if ok, outcome, cerr := s.confirmOutbound(ctx, call.MachineID, call.SessionID, call.Name, string(raw), call.Name, raw); cerr != nil || !ok {
			out, err = todoNotAllowed(outcome, cerr)
			break
		}
		fallthrough
	case projects.StreamListTool:
		out, err = s.projects().StreamTool(ctx, call.Name, raw)
	default:
		return proto.TextResult("unknown tool "+call.Name, true)
	}
	if err != nil {
		return proto.TextResult(i18n.Localize(err, s.lang(ctx)), true)
	}
	return proto.TextResult(out, false)
}

type projectToolManagerSettings struct {
	PoolID    *string `json:"pool_id"`
	MachineID *string `json:"machine_id"`
	Cwd       *string `json:"cwd"`
}

func (m *projectToolManagerSettings) toWire(base *assistantwire.LeaderSettings) *assistantwire.LeaderSettings {
	if m == nil {
		return base
	}
	var out assistantwire.LeaderSettings
	if base != nil {
		out = *base
	}
	if m.PoolID != nil {
		out.PoolID = proto.ExecutionPoolID(strings.TrimSpace(*m.PoolID))
	}
	if m.MachineID != nil {
		out.MachineID = wireids.MachineID(strings.TrimSpace(*m.MachineID))
	}
	if m.Cwd != nil {
		out.Cwd = strings.TrimSpace(*m.Cwd)
	}
	return &out
}

func (s *Service) toolProjectList(ctx context.Context, raw json.RawMessage) (string, error) {
	var in struct {
		IncludeRetired bool `json:"include_retired"`
	}
	if len(raw) > 0 {
		if err := jsonv2.Unmarshal(raw, &in, jsonv2.RejectUnknownMembers(true)); err != nil {
			return "", fmt.Errorf("arguments: %w", err)
		}
	}
	list, err := s.projects().ListProjects(ctx)
	if err != nil {
		return "", err
	}
	filtered := make([]assistantwire.ProjectRecord, 0, len(list))
	for _, p := range list {
		if !in.IncludeRetired && projects.RetiredProject(p) {
			continue
		}
		filtered = append(filtered, p)
	}
	body, err := json.Marshal(map[string]any{"projects": filtered})
	return string(body), err
}

func (s *Service) toolProjectCreate(ctx context.Context, call ToolCall, raw json.RawMessage) (string, error) {
	var in struct {
		Name            string                        `json:"name"`
		ID              string                        `json:"id"`
		Description     string                        `json:"description"`
		Scope           string                        `json:"scope"`
		DefaultPool     string                        `json:"default_pool"`
		ManagerSettings *projectToolManagerSettings   `json:"manager_settings"`
		Signals         *assistantwire.ProjectSignals `json:"signals"`
	}
	if err := jsonv2.Unmarshal(raw, &in, jsonv2.RejectUnknownMembers(true)); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return "", errors.New("name is required")
	}
	text := strings.TrimSpace(name + "\n" + in.Description + "\n" + in.Scope)
	if ok, outcome, err := s.confirmOutbound(ctx, call.MachineID, call.SessionID, projectCreateTool, text, name, raw); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	rec := assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{
			ID:              assistantwire.ProjectID(strings.TrimSpace(in.ID)),
			Name:            name,
			Description:     in.Description,
			Scope:           in.Scope,
			DefaultPool:     strings.TrimSpace(in.DefaultPool),
			ManagerSettings: in.ManagerSettings.toWire(nil),
		},
	}
	if in.Signals != nil {
		rec.Signals = *in.Signals
	}
	saved, err := s.projects().CreateProject(ctx, rec)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(saved)
	return string(body), err
}

func (s *Service) toolProjectUpdate(ctx context.Context, call ToolCall, raw json.RawMessage) (string, error) {
	var in struct {
		ID              string                        `json:"id"`
		Name            *string                       `json:"name"`
		Description     *string                       `json:"description"`
		Scope           *string                       `json:"scope"`
		DefaultPool     *string                       `json:"default_pool"`
		ManagerSettings *projectToolManagerSettings   `json:"manager_settings"`
		Signals         *assistantwire.ProjectSignals `json:"signals"`
	}
	if err := jsonv2.Unmarshal(raw, &in, jsonv2.RejectUnknownMembers(true)); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return "", errors.New("id is required")
	}
	if in.Name == nil && in.Description == nil && in.Scope == nil && in.DefaultPool == nil && in.ManagerSettings == nil && in.Signals == nil {
		return "", errors.New("nothing to change: give name, description, scope, default_pool, manager_settings or signals")
	}
	if err := s.initializeProjectTree(ctx); err != nil {
		return "", err
	}
	current, err := s.projectStore().GetProject(ctx, assistantwire.ProjectID(id))
	if err != nil {
		return "", err
	}
	if in.Name != nil {
		current.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		current.Description = *in.Description
	}
	if in.Scope != nil {
		current.Scope = *in.Scope
	}
	if in.DefaultPool != nil {
		current.DefaultPool = strings.TrimSpace(*in.DefaultPool)
	}
	if in.ManagerSettings != nil {
		current.ManagerSettings = in.ManagerSettings.toWire(current.ManagerSettings)
	}
	if in.Signals != nil {
		current.Signals = *in.Signals
	}
	text := strings.TrimSpace(current.Name + "\n" + current.Description + "\n" + current.Scope)
	if ok, outcome, err := s.confirmOutbound(ctx, call.MachineID, call.SessionID, projectUpdateTool, text, current.Name, raw); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	saved, err := s.projects().UpdateProject(ctx, current)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(saved)
	return string(body), err
}
