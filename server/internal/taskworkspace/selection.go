package taskworkspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/workspacenaming"
	"strings"
)

const (
	workspaceBackend   = "backend"
	workspaceContainer = "container"
	workspaceNew       = "new"
	workspaceExisting  = "existing"
	workspaceNone      = "none"
	workspaceScratch   = "scratch"
)

// selection is a task-level policy, separate from its resolved checkout. The
// object variants leave room for future repository entries without changing cwd.
type selection struct {
	Mode      string
	Existing  string
	Queue     bool
	Branch    string
	Backend   *backendselection
	Container *containerselection
}

// backendselection references a saved naming plan for the target to-do.
type backendselection struct {
	OperationID string `json:"operation_id"`
	Host        string `json:"host,omitempty"`
}

// containerselection selects a multi-repository container backend workspace:
// saved repository IDs to plan/prepare on the target machine, an existing saved/prepared
// container operation_id on todo_id, or both to pin a stable operation_id.
type containerselection struct {
	SelectedRepoIDs []string `json:"selected_repo_ids,omitempty"`
	OperationID     string   `json:"operation_id,omitempty"`
	Host            string   `json:"host,omitempty"`
}

func (w *selection) UnmarshalJSON(raw []byte) error {
	*w = selection{}
	if err := w.parseJSON(raw); err != nil {
		return fmt.Errorf(`invalid workspace: %w. Examples: "none", "scratch", {"new":{"branch":"task/example"}}, {"existing":"/path/to/checkout","queue":false}, {"backend":{"operation_id":"op-example"}}, or {"container":{"selected_repo_ids":["repo-example"]}}`, err)
	}
	return nil
}

func (w *selection) parseJSON(raw []byte) error {
	var mode string
	if json.Unmarshal(raw, &mode) == nil {
		if mode != workspaceNew && mode != workspaceNone && mode != workspaceScratch {
			return fmt.Errorf("unknown workspace mode %q", mode)
		}
		w.Mode = mode
		return nil
	}
	var in struct {
		Backend   *backendselection   `json:"backend"`
		Container *containerselection `json:"container"`
		Existing  string              `json:"existing"`
		Queue     bool                `json:"queue"`
		None      json.RawMessage     `json:"none"`
		Scratch   json.RawMessage     `json:"scratch"`
		New       *struct {
			Branch string `json:"branch"`
		} `json:"new"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return err
	}
	if in.None != nil || in.Scratch != nil {
		mode := workspaceNone
		if in.None == nil {
			mode = workspaceScratch
		}
		// Check field presence, including duplicate keys and explicit false or null values.
		fields := json.NewDecoder(bytes.NewReader(raw))
		_, _ = fields.Token() // opening brace
		_, _ = fields.Token() // first key
		var enabled bool
		if err := fields.Decode(&enabled); err != nil || !enabled || fields.More() {
			return fmt.Errorf("workspace.%s shorthand must be true and the only field", mode)
		}
		w.Mode = mode
		return nil
	}
	in.Existing = strings.TrimSpace(in.Existing)
	if in.Backend != nil {
		if in.Container != nil || in.New != nil || in.Existing != "" || in.Queue || !workspacenaming.ValidOperationID(in.Backend.OperationID) {
			return fmt.Errorf("workspace.backend requires a single saved operation_id")
		}
		w.Mode, w.Backend = workspaceBackend, in.Backend
		return nil
	}
	if in.Container != nil {
		if in.New != nil || in.Existing != "" || in.Queue {
			return errors.New("workspace must select exactly one mode")
		}
		sel := &containerselection{
			OperationID: strings.TrimSpace(in.Container.OperationID),
			Host:        strings.TrimSpace(in.Container.Host),
		}
		if sel.OperationID != "" && !workspacenaming.ValidOperationID(sel.OperationID) {
			return fmt.Errorf("workspace.container.operation_id is invalid")
		}
		if len(in.Container.SelectedRepoIDs) > repository.MaxTaskRepositories {
			return fmt.Errorf("workspace.container.selected_repo_ids exceeds maximum of %d repositories", repository.MaxTaskRepositories)
		}
		if len(in.Container.SelectedRepoIDs) > 0 {
			seen := make(map[string]bool, len(in.Container.SelectedRepoIDs))
			sel.SelectedRepoIDs = make([]string, 0, len(in.Container.SelectedRepoIDs))
			for _, id := range in.Container.SelectedRepoIDs {
				id = strings.TrimSpace(id)
				if id == "" || len(id) > 80 {
					return fmt.Errorf("workspace.container.selected_repo_ids contains an invalid repository id")
				}
				if seen[id] {
					return fmt.Errorf("workspace.container.selected_repo_ids contains duplicate repository id %q", id)
				}
				seen[id] = true
				sel.SelectedRepoIDs = append(sel.SelectedRepoIDs, id)
			}
		}
		if len(sel.SelectedRepoIDs) == 0 && sel.OperationID == "" {
			return fmt.Errorf("workspace.container requires selected_repo_ids or operation_id")
		}
		w.Mode, w.Container = workspaceContainer, sel
		return nil
	}
	if in.Existing != "" && in.New == nil {
		w.Mode, w.Existing, w.Queue = workspaceExisting, in.Existing, in.Queue
		return nil
	}
	if in.New != nil && in.Existing == "" && !in.Queue {
		w.Mode, w.Branch = workspaceNew, strings.TrimSpace(in.New.Branch)
		return nil
	}
	return errors.New("workspace must select exactly one mode")
}

func (w selection) MarshalJSON() ([]byte, error) {
	switch w.Mode {
	case workspaceBackend:
		return json.Marshal(map[string]any{"backend": w.Backend})
	case workspaceContainer:
		return json.Marshal(map[string]any{"container": w.Container})
	case workspaceExisting:
		if w.Queue {
			return json.Marshal(map[string]any{"existing": w.Existing, "queue": true})
		}
		return json.Marshal(map[string]string{"existing": w.Existing})
	case workspaceNew:
		if w.Branch != "" {
			return json.Marshal(map[string]any{"new": map[string]string{"branch": w.Branch}})
		}
	}
	return json.Marshal(w.Mode)
}

// SelectionVisitor receives a validated workspace choice without exporting another mutable wire record.
type SelectionVisitor interface {
	VisitWorkspace(mode, existing, branch string, queue bool)
	VisitBackend(operation, host string)
	VisitContainer(repos []string, operation, host string)
}

// DecodeSelection parses a workspace choice and visits only the validated mode.
func DecodeSelection(raw []byte, visitor SelectionVisitor) error {
	var choice selection
	if err := choice.UnmarshalJSON(raw); err != nil {
		return err
	}
	switch choice.Mode {
	case workspaceBackend:
		visitor.VisitBackend(choice.Backend.OperationID, choice.Backend.Host)
	case workspaceContainer:
		visitor.VisitContainer(choice.Container.SelectedRepoIDs, choice.Container.OperationID, choice.Container.Host)
	default:
		visitor.VisitWorkspace(choice.Mode, choice.Existing, choice.Branch, choice.Queue)
	}
	return nil
}
