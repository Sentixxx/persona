package assistant

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The managed rulebook calls an extension makes (docs/assistant/rulebooks.md), relayed by the extension manager after
// it checked the extension's live grant (assistantwire.EntriesReader / EntriesWriter). The assistant holds the rest:
// only type rule entries of a rulebook the owner set up (no other memory), the writer (the owner on the extension's
// app screen, or a conversation of the rulebook's writer roles) and the atomic ledger write.

// rulebooksRequest answers the managed rulebook calls; false for any other method.
func (s *Service) rulebooksRequest(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	switch method {
	case assistantwire.MethodAssistantRulebooksList:
		var p assistantwire.RulebooksListParams
		if err := strictParams(method, params, &p); err != nil {
			return nil, true, err
		}
		if id := assistantwire.EntriesReader(ctx); id != "" {
			if allowed, _ := s.entriesReadAccess(id); !allowed {
				return nil, true, rulebookDenied(method, extwire.ScopeAssistantEntriesRead)
			}
		}
		return assistantwire.RulebooksListResult{Rulebooks: s.LoadRulebooks(ctx)}, true, nil
	case assistantwire.MethodAssistantEntriesWrite:
		var p assistantwire.EntriesWriteParams
		if err := strictParams(method, params, &p); err != nil {
			return nil, true, err
		}
		out, err := s.writeRulebookEntry(ctx, p, time.Now())
		return out, true, err
	case assistantwire.MethodAssistantEntriesWithdraw:
		var p assistantwire.EntriesWithdrawParams
		if err := strictParams(method, params, &p); err != nil {
			return nil, true, err
		}
		out, err := s.withdrawRulebookEntry(ctx, p)
		return out, true, err
	}
	return nil, false, nil
}

type ruleEntriesStore interface {
	AssistantEntry(context.Context, string) (proto.AssistantEntry, error)
	WriteAssistantRuleEntry(context.Context, db.RuleEntryWrite) (db.RuleEntryWritten, error)
}

func (s *Service) ruleEntriesDB() ruleEntriesStore {
	st, _ := s.store().(ruleEntriesStore)
	return st
}

// rulebookWriter is who makes a managed write: the extension, and whether the owner made it on its app screen.
type rulebookWriter struct {
	extension string
	owner     bool
}

// rulebookWriterFor checks that the write may be made to cfg: by the owner on the extension's app screen (the
// extension manager spent the owner token, and the rulebook takes writes from the app), or for a conversation of one
// of cfg's writer roles.
func (s *Service) rulebookWriterFor(ctx context.Context, method string, cfg assistantwire.RulebookConfig, callerSession string) (rulebookWriter, error) {
	ext, owner := assistantwire.EntriesWriter(ctx)
	if ext == "" {
		return rulebookWriter{}, rulebookDenied(method, extwire.ScopeAssistantEntriesWrite)
	}
	if owner && cfg.Writers.AppUI {
		return rulebookWriter{extension: ext, owner: true}, nil
	}
	if s.rulebookWriterRole(ctx, cfg, callerSession) {
		return rulebookWriter{extension: ext}, nil
	}
	return rulebookWriter{}, &rpc.Error{Code: "permission_denied", Message: method + ": rulebook " + cfg.Slug + " takes this write only from the owner on the app screen or a conversation of its writer roles"}
}

// rulebookWriterRole says whether conversation session (its id, or machine/id) holds one of cfg's writer roles: main is
// the main conversation; leader any leader; leader:<x> the leader whose conversation id or direction project is x.
func (s *Service) rulebookWriterRole(ctx context.Context, cfg assistantwire.RulebookConfig, session string) bool {
	session = strings.TrimSpace(session)
	if i := strings.LastIndex(session, "/"); i >= 0 {
		session = session[i+1:]
	}
	if session == "" {
		return false
	}
	main := s.settings(ctx).Main
	leader := s.isLeader(ctx, session)
	for _, role := range cfg.Writers.Roles {
		switch {
		case role == "main":
			if main != "" && session == main {
				return true
			}
		case role == "leader":
			if leader {
				return true
			}
		case strings.HasPrefix(role, "leader:") && leader:
			want := strings.TrimPrefix(role, "leader:")
			if want == session {
				return true
			}
			if d, ok, _ := s.directionSnapshot(ctx, session); ok && d.Project != "" && d.Project == want {
				return true
			}
		}
	}
	return false
}

// managedRule is the rulebook e belongs to, when it is a rule of a rulebook the owner set up (E8: the write scope
// reaches no other entry).
func (s *Service) managedRule(ctx context.Context, method string, e proto.AssistantEntry) (assistantwire.RulebookConfig, error) {
	if e.Type != "rule" || e.Rule == nil || strings.TrimSpace(e.Rule.Rulebook) == "" {
		return assistantwire.RulebookConfig{}, rulebookDenied(method, extwire.ScopeAssistantEntriesWrite)
	}
	cfg, ok := s.rulebook(ctx, e.Rule.Rulebook)
	if !ok {
		return cfg, &rpc.Error{Code: "permission_denied", Message: method + ": rulebook " + e.Rule.Rulebook + " is not set up (assistant.rulebooks)"}
	}
	return cfg, nil
}

func (s *Service) writeRulebookEntry(ctx context.Context, p assistantwire.EntriesWriteParams, now time.Time) (assistantwire.EntriesWriteResult, error) {
	const method = assistantwire.MethodAssistantEntriesWrite
	st := s.ruleEntriesDB()
	if st == nil {
		return assistantwire.EntriesWriteResult{}, errors.New("entries require the manager database")
	}
	e := p.Entry
	e.Type = strings.TrimSpace(e.Type)
	e.Text = strings.TrimSpace(e.Text)
	if e.Rule != nil {
		rule := *e.Rule
		rule.Rulebook, rule.Key, rule.Group = strings.TrimSpace(rule.Rulebook), strings.TrimSpace(rule.Key), strings.TrimSpace(rule.Group)
		e.Rule = &rule
	}
	cfg, err := s.managedRule(ctx, method, e)
	if err != nil {
		return assistantwire.EntriesWriteResult{}, err
	}
	w, err := s.rulebookWriterFor(ctx, method, cfg, p.CallerSession)
	if err != nil {
		return assistantwire.EntriesWriteResult{}, err
	}
	if e.Status == "" {
		e.Status = "active"
	}
	if e.Status != "active" {
		return assistantwire.EntriesWriteResult{}, conversationsInvalid(method, "a write is active; withdraw with assistant.entries.withdraw")
	}
	if e.Decision != nil {
		return assistantwire.EntriesWriteResult{}, conversationsInvalid(method, "a rule has no decision fields")
	}
	if e.ExpiresAt != nil && !e.ExpiresAt.After(now) {
		return assistantwire.EntriesWriteResult{}, conversationsInvalid(method, "expires_at is in the past")
	}
	personal := false
	replace := ledgerIDs(p.ReplaceIDs)
	for _, id := range append([]string{e.Supersedes}, replace...) {
		if id == "" {
			continue
		}
		old, err := st.AssistantEntry(ctx, id)
		if errors.Is(err, db.ErrEntryNotFound) {
			return assistantwire.EntriesWriteResult{}, &rpc.Error{Code: "not_found", Message: method + ": no entry " + id}
		}
		if err != nil {
			return assistantwire.EntriesWriteResult{}, err
		}
		if old.Type != "rule" || old.Rule == nil || old.Rule.Rulebook != cfg.Slug {
			return assistantwire.EntriesWriteResult{}, rulebookDenied(method, extwire.ScopeAssistantEntriesWrite)
		}
		personal = personal || id == e.Supersedes && old.Scope.Personal // a personal rule's successor stays personal
	}
	e.ID = rulebookRecordID("write", w.extension, p.IdempotencyKey)
	e.At = time.Time{}
	e.Scope = rulebookScope(cfg, e.Scope)
	e.Scope.Personal = e.Scope.Personal || personal
	s.stampRulebookWriter(&e, w, e.Text)
	if err := validRuleEntry(e); err != nil {
		return assistantwire.EntriesWriteResult{}, conversationsInvalid(method, err.Error())
	}
	out, err := st.WriteAssistantRuleEntry(ctx, db.RuleEntryWrite{Entry: e, ReplaceIDs: replace, ExpectedHeadID: strings.TrimSpace(string(p.ExpectedHeadID))})
	if err != nil {
		return assistantwire.EntriesWriteResult{}, rulebookWriteErr(method, err)
	}
	if out.Deduplicated && (out.Entry.Rule == nil || out.Entry.Rule.Rulebook != cfg.Slug) {
		return assistantwire.EntriesWriteResult{}, &rpc.Error{Code: assistantwire.CodeConflict, Message: method + ": idempotency_key was used for another rulebook"}
	}
	if !out.Deduplicated {
		s.rulebookChanged(out.Entry.ID, out.Entry.ID, "active", cfg.Slug, out.Entry.Scope.Personal)
		for _, id := range out.ReplacedIDs {
			s.rulebookChanged(id, db.RetirementID(out.Entry.ID, id), "superseded", cfg.Slug, out.Entry.Scope.Personal)
		}
	}
	id := assistantwire.LedgerEntryID(out.Entry.ID)
	return assistantwire.EntriesWriteResult{Entry: out.Entry, ID: id, HeadID: id, ReplacedIDs: wireLedgerIDs(out.ReplacedIDs), Deduplicated: out.Deduplicated}, nil
}

func (s *Service) withdrawRulebookEntry(ctx context.Context, p assistantwire.EntriesWithdrawParams) (assistantwire.EntriesWithdrawResult, error) {
	const method = assistantwire.MethodAssistantEntriesWithdraw
	st := s.ruleEntriesDB()
	if st == nil {
		return assistantwire.EntriesWithdrawResult{}, errors.New("entries require the manager database")
	}
	id := strings.TrimSpace(string(p.ID))
	p.Status, p.Reason = strings.TrimSpace(p.Status), strings.TrimSpace(p.Reason)
	if id == "" || p.Reason == "" || !slices.Contains([]string{"superseded", "wrong"}, p.Status) {
		return assistantwire.EntriesWithdrawResult{}, conversationsInvalid(method, "id, reason and status superseded or wrong are required")
	}
	target, err := st.AssistantEntry(ctx, id)
	if errors.Is(err, db.ErrEntryNotFound) {
		return assistantwire.EntriesWithdrawResult{}, &rpc.Error{Code: "not_found", Message: method + ": no entry " + id}
	}
	if err != nil {
		return assistantwire.EntriesWithdrawResult{}, err
	}
	cfg, err := s.managedRule(ctx, method, target)
	if err != nil {
		return assistantwire.EntriesWithdrawResult{}, err
	}
	w, err := s.rulebookWriterFor(ctx, method, cfg, p.CallerSession)
	if err != nil {
		return assistantwire.EntriesWithdrawResult{}, err
	}
	rule := *target.Rule
	rule.SupersedeNote = p.Reason
	rec := target
	rec.Rule = &rule
	rec.ID = rulebookRecordID("withdraw", w.extension, p.IdempotencyKey)
	rec.Supersedes = target.ID
	rec.Status = p.Status
	rec.At = time.Time{}
	rec.ExpiresAt = nil
	rec.ExtID = ""
	s.stampRulebookWriter(&rec, w, p.Reason)
	if err := validRuleEntry(rec); err != nil {
		return assistantwire.EntriesWithdrawResult{}, conversationsInvalid(method, err.Error())
	}
	out, err := st.WriteAssistantRuleEntry(ctx, db.RuleEntryWrite{Entry: rec, ExpectedHeadID: strings.TrimSpace(string(p.ExpectedHeadID))})
	if err != nil {
		return assistantwire.EntriesWithdrawResult{}, rulebookWriteErr(method, err)
	}
	if out.Deduplicated && out.Entry.Supersedes != target.ID {
		return assistantwire.EntriesWithdrawResult{}, &rpc.Error{Code: assistantwire.CodeConflict, Message: method + ": idempotency_key was used for another entry"}
	}
	if !out.Deduplicated {
		s.rulebookChanged(target.ID, out.Entry.ID, p.Status, cfg.Slug, out.Entry.Scope.Personal)
	}
	rid := assistantwire.LedgerEntryID(out.Entry.ID)
	return assistantwire.EntriesWithdrawResult{Entry: out.Entry, ID: rid, HeadID: rid}, nil
}

// stampRulebookWriter sets who wrote e: the owner's own words on the extension's screen (user, verbatim, its source the
// screen), or the extension's curation (enkeep, agent trust) that can never claim the owner's.
func (s *Service) stampRulebookWriter(e *proto.AssistantEntry, w rulebookWriter, words string) {
	if w.owner {
		e.By, e.Trust = "user", "user_verbatim"
		e.Source = proto.AssistantEntrySource{UI: w.extension}
		e.Quote = words
		e.RelayedVia = []string{}
		return
	}
	e.By, e.Trust = "enkeep", "agent"
	e.Source.UI = ""
}

// rulebookScope is the scope a rulebook's entry is stored with: the entry's own where it names one, else the rulebook's,
// executor assistant by default. Personal is kept when either says so.
func rulebookScope(cfg assistantwire.RulebookConfig, in proto.AssistantEntryScope) proto.AssistantEntryScope {
	out := in
	if out.Executor == "" {
		out.Executor = cfg.Scope.Executor
	}
	if out.Executor == "" {
		out.Executor = "assistant"
	}
	if len(out.Machine) == 0 {
		out.Machine = slices.Clone(cfg.Scope.Machine)
	}
	if len(out.Project) == 0 {
		out.Project = slices.Clone(cfg.Scope.Project)
	}
	out.Personal = out.Personal || cfg.Scope.Personal
	return out
}

// rulebookRecordID is a new entry's id: derived from the writing extension and its idempotency key, so a repeat finds
// the first write; random without a key.
func rulebookRecordID(kind, extension, key string) string {
	if key = strings.TrimSpace(key); key != "" {
		return entrySourceID("rulebook", kind, extension, key)
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "entry_" + hex.EncodeToString(b)
}

// rulebookChanged tells subscribed extensions that entry id changed (record is the appended entry).
func (s *Service) rulebookChanged(id, record, status, rulebook string, personal bool) {
	s.rulebookViewChanged(rulebook) // its copy on a computer follows, debounced (rulebook_materialize.go)
	publisher, ok := s.hub.(entriesEventPublisher)
	if !ok {
		return
	}
	if err := publisher.EntriesEvent(assistantwire.EventAssistantEntriesChanged, assistantwire.AssistantEntriesChanged{ID: id, RecordID: record, Status: status, Rulebook: rulebook, Personal: personal}); err != nil {
		s.logf("entries: change notification could not be delivered")
	}
}

func rulebookDenied(method, scope string) error {
	data, _ := json.Marshal(map[string]string{"scope": scope})
	return &rpc.Error{Code: "permission_denied", Message: method + " is limited to rules of a managed rulebook (" + scope + ")", Data: data}
}

// rulebookWriteErr codes a ledger failure for the extension: conflict with the current head, not_found, or
// invalid_params for an entry the ledger refuses.
func rulebookWriteErr(method string, err error) error {
	var c *db.EntryConflictError
	switch {
	case errors.As(err, &c):
		data, _ := json.Marshal(assistantwire.EntriesConflict{CurrentHeadID: assistantwire.LedgerEntryID(c.CurrentHeadID), ExistingID: assistantwire.LedgerEntryID(c.ExistingID)})
		return &rpc.Error{Code: assistantwire.CodeConflict, Message: method + ": " + c.Reason, Data: data}
	case errors.Is(err, db.ErrEntryNotFound):
		return &rpc.Error{Code: "not_found", Message: method + ": " + err.Error()}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	}
	return err
}

// validRuleEntry is the ledger's own check of e, made before the write so a refusal is the caller's invalid_params.
func validRuleEntry(e proto.AssistantEntry) error {
	db.NormalizeAssistantEntry(&e)
	return db.ValidateAssistantEntry(e)
}

func ledgerIDs(in []assistantwire.LedgerEntryID) []string {
	out := make([]string, 0, len(in))
	for _, id := range in {
		out = append(out, strings.TrimSpace(string(id)))
	}
	return out
}

func wireLedgerIDs(in []string) []assistantwire.LedgerEntryID {
	out := make([]assistantwire.LedgerEntryID, 0, len(in))
	for _, id := range in {
		out = append(out, assistantwire.LedgerEntryID(id))
	}
	return out
}
