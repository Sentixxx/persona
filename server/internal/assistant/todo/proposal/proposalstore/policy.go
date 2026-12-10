// Package proposalstore persists advisory close proposals and routes their cards.
// Sweeps never close tasks; explicit acceptance uses the host's normal review path.
//
//persona:layer application
package proposalstore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidencestore"
	"github.com/nwverse/persona/server/internal/assistant/todo/proposal/proposaladapt"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Policy adapts the observation and proposal contracts to the pure fingerprint.
type Policy struct{}

func Install() { db.RegisterTodoProposalPolicy(Policy{}) }

func (Policy) Project(in db.TodoProposalInput) (db.TodoProposalProof, error) {
	var out db.TodoProposalProof
	if err := (evidencestore.Policy{}).Check(in.Criteria, in.Observations); err != nil {
		return out, nil
	}
	record := proposaladapt.Record{Watermark: in.Todo.UpdatedAt}
	if in.Todo.ReopenedAt != nil {
		record.ReopenedAt = *in.Todo.ReopenedAt
	}
	for _, c := range in.Criteria {
		if c.ID == "" || c.State != "met" || c.Evidence == "" {
			return out, nil
		}
		record.Criteria = append(record.Criteria, c.ID)
		for _, a := range c.Artifacts {
			if a.Kind != "pr" {
				continue
			}
			key, err := evidencestore.CanonicalPR(a.URL)
			if err != nil {
				return out, nil
			}
			found := false
			for _, f := range in.Observations {
				if f.CriterionID != c.ID || f.ArtifactKey != key {
					continue
				}
				found = true
				changed := f.StateChangedAt
				if f.VersionChangedAt.After(changed) {
					changed = f.VersionChangedAt
				}
				record = proposaladapt.AppendFact(record, proposaladapt.Record{Criterion: c.ID, Artifact: key, State: f.State, Head: f.HeadOID, ChangedAt: changed})
				break
			}
			if !found {
				return out, nil
			}
		}
	}
	record = proposaladapt.Build(record)
	// Task content, claims and execution identity fence edits independently of the
	// evidence fingerprint. Collection timestamps and reminder metadata are absent.
	version, _ := json.Marshal(struct {
		Title, Notes string
		Reopened     *time.Time
		Run          db.TodoRun
		Criteria     []db.TodoCriterion
	}{in.Todo.Title, in.Todo.Notes, in.Todo.ReopenedAt, in.Run, in.Criteria})
	sum := sha256.Sum256(version)
	return db.TodoProposalProof{Fingerprint: record.Fingerprint, ContentVersion: hex.EncodeToString(sum[:]), EvidenceAt: record.EvidenceAt, Watermark: record.Watermark, Ready: record.Ready}, nil
}

func text(language, key string) string {
	return i18n.T(i18n.Lang(language), "assistant-close_proposal."+key)
}

// Card uses the existing generic renderer and native confirmation prompts.
// Owner actions are settled by the proposal handler, never a model turn.
func (Policy) Card(p db.TodoProposalRow) (db.AssistantViewRow, db.FeedRow, error) {
	state, _ := json.Marshal(db.TodoProposalAction{ID: p.ID, Version: p.Version, ResolvedAt: p.CreatedAt})
	view := wire.View{Title: text(p.Language, "title"), Fallback: text(p.Language, "advisory") + " " + p.Title, State: string(state), Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentText, Text: p.Title}, {Type: wire.ComponentText, Text: text(p.Language, p.Status), Style: wire.TextStyleSecondary},
		{Type: wire.ComponentButton, Title: text(p.Language, "review"), Action: &wire.Action{ID: "review", Open: "persona://task/" + p.TodoID}},
	}}}}
	button := func(action string, confirm bool) wire.Component {
		a := &wire.Action{ID: action, Reply: text(p.Language, action)}
		if confirm {
			a.Confirm = text(p.Language, action+"_confirm")
		}
		return wire.Component{Type: wire.ComponentButton, Title: text(p.Language, action), Action: a}
	}
	switch p.Status {
	case "pending":
		view.Sections[0].Items = append(view.Sections[0].Items, button("accept", true), button("dismiss", false))
	case "accepted":
		view.Sections[0].Items = append(view.Sections[0].Items, button("undo", true))
	}
	raw, err := json.Marshal(view)
	if err != nil {
		return db.AssistantViewRow{}, db.FeedRow{}, err
	}
	v := db.AssistantViewRow{ID: p.ID, Conversation: p.Recipient, MachineID: p.MachineID, Version: p.Version, View: raw, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt}
	body, _ := json.Marshal(map[string]any{"view": wire.AssistantView{ID: p.ID, Conversation: p.Recipient, Version: p.Version, View: view, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt}})
	return v, db.FeedRow{ID: "feed_" + p.ID, Conversation: p.Recipient, Kind: "view", Ref: p.ID, Body: body, At: p.CreatedAt}, nil
}

// ReviewArgs preserves the normal review contract and its gate inputs; the task
// and terminal verdict cannot be substituted by a caller's nested JSON.
func ReviewArgs(p db.TodoProposalRow, in db.TodoProposalInput, raw json.RawMessage) (json.RawMessage, error) {
	values := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &values); err != nil {
			return nil, err
		}
	}
	if values == nil {
		values = map[string]any{}
	}
	if _, ok := values["checks"]; !ok {
		checks := []db.CriterionCheck{}
		for _, c := range in.Criteria {
			checks = append(checks, db.CriterionCheck{Criterion: c.Criterion, Met: true, Evidence: c.Evidence, Artifacts: slices.Clone(c.Artifacts)})
		}
		values["checks"] = checks
	}
	values["todo_id"], values["verdict"], values["outcome"], values["user_check"] = p.TodoID, "accepted", "done", false
	if _, ok := values["reason"]; !ok {
		values["reason"] = text(p.Language, "reason")
	}
	return json.Marshal(values)
}

// Validate is an early refusal; the normal review transaction repeats the fence.
func Validate(p db.TodoProposalRow, in db.TodoProposalInput, a db.TodoProposalAction) error {
	proof, err := (Policy{}).Project(in)
	if err != nil {
		return err
	}
	if p.Status != "pending" || p.Version != a.Version || p.ID != a.ID || !proof.Ready || p.Fingerprint != proof.Fingerprint || p.ContentVersion != proof.ContentVersion || a.ResolvedAt.Before(proof.Watermark) || a.ResolvedAt.Before(p.EvidenceAt) {
		return fmt.Errorf("%w", db.ErrTodoProposalChanged)
	}
	return nil
}
