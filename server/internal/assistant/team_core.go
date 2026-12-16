package assistant

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/team/teamadapt"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The bridge to team mode's domain package (assistant/team and its adapter): the stream filter, the directive
// protocol and the named policies. Everything else in team mode goes through these few functions.

// The built-in policy names (teamadapt's registry defaults).
const (
	teamDefaultReuse   = "default-main"
	teamHarnessOff     = "off"
	teamHarnessDefault = "default"
	teamDefaultDigest  = "default"
)

// The reuse policy's refusals the owner is told in their own words (teamReason).
const (
	teamReasonMainMissing   = "main route missing"
	teamReasonLeaderMissing = "create the project and its leader first"
	teamReasonNewDisabled   = "new execution layers are disabled"
)

// teamDirective is one validated directive of a front turn.
type teamDirective struct {
	ID, Op, Route, Reuse, Brief, Intent, Project, TodoID, Question string
	Options                                                        []string
	raw                                                            json.RawMessage // as recorded in team_directives
}

func teamDirectiveFrom(r teamadapt.Record) teamDirective {
	d := teamDirective{ID: r.ID, Op: r.Op, Route: r.Route, Reuse: r.Reuse, Brief: r.Brief, Intent: r.Intent, Project: r.Project,
		TodoID: r.TodoID, Question: r.Question, Options: r.Options}
	d.raw, _ = json.Marshal(r)
	return d
}

// teamDirectiveOf reads a recorded directive back.
func teamDirectiveOf(payload json.RawMessage) (teamDirective, bool) {
	var r teamadapt.Record
	if json.Unmarshal(payload, &r) != nil || r.ID == "" || r.Op == "" {
		return teamDirective{}, false
	}
	return teamDirectiveFrom(r), true
}

// parseTeamControl validates a turn's control block. problems are the corrections to ask the front for; a block
// that was never closed (its JSON is cut) or that something follows is one.
func parseTeamControl(end teamStreamEnd, allowNew bool) ([]teamDirective, []string) {
	if !end.closed {
		return nil, []string{"the <persona-control> block was not closed with </persona-control>"}
	}
	if end.extra {
		// Words after the block (a retraction, a second block) are hidden from the owner: nothing of it may run.
		return nil, []string{"nothing may follow </persona-control>: the block must be the very end of the answer, and there is only one"}
	}
	raw := end.control
	records, errs := teamadapt.ParseDirectives(strings.TrimSpace(raw), allowNew)
	if len(errs) > 0 {
		out := make([]string, 0, len(errs))
		for _, err := range errs {
			out = append(out, err.Error())
		}
		return nil, out
	}
	list := make([]teamDirective, 0, len(records))
	for _, r := range records {
		list = append(list, teamDirectiveFrom(r))
	}
	return list, nil
}

// teamOnceID is directive id of front turn seq's idempotency key (its relay once id).
func teamOnceID(conversation string, seq int, id string) string {
	k, err := teamadapt.Key(conversation, int64(seq), id)
	if err != nil {
		return "teamdir:" + conversation + ":invalid:" + id
	}
	return k.Key
}

// ---- the stream filter ----

type teamStream struct{ f teamadapt.Filter }

type teamStreamEnd struct {
	body, control         string
	opened, closed, extra bool
}

func newTeamStream() *teamStream { return &teamStream{} }

// feed takes a streamed chunk and answers the text now safe to show.
func (t *teamStream) feed(chunk string) string { return t.f.Feed(chunk).Delta }

// finish ends the stream: the visible reply and the control block, if one was opened.
func (t *teamStream) finish() teamStreamEnd {
	r := t.f.Finish()
	return teamStreamEnd{body: r.Text, control: r.RawJSON, opened: r.Opened, closed: r.Closed, extra: r.Trailing}
}

// ---- policies ----

// teamRegistry is the manager's registry of named policies: the built-in ones, and any a build registers.
type teamRegistry struct{ r teamadapt.Registry }

func (s *Service) teamRegistry() *teamRegistry {
	b := &s.team
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.registry == nil {
		b.registry = &teamRegistry{}
	}
	return b.registry
}

func (*teamRegistry) reuseNames() []string   { return []string{teamDefaultReuse} }
func (*teamRegistry) harnessNames() []string { return []string{teamHarnessOff, teamHarnessDefault} }
func (*teamRegistry) digestNames() []string  { return []string{teamDefaultDigest} }

// check refuses a policy name the registry does not know.
func (g *teamRegistry) check(t teamSettings) error {
	if t.ReusePolicy != "" && g.r.Decide(t.ReusePolicy, teamadapt.Record{}).Fallback {
		return i18n.Err("assistant-team.bad_policy", i18n.Args{"kind": "reuse", "name": t.ReusePolicy})
	}
	if t.HarnessPolicy != "" && g.r.Resolve(t.HarnessPolicy, teamadapt.Record{Intent: "chat"}).Fallback {
		return i18n.Err("assistant-team.bad_policy", i18n.Args{"kind": "harness", "name": t.HarnessPolicy})
	}
	if t.Digest != "" && g.r.Build(t.Digest, teamadapt.Record{}).Fallback {
		return i18n.Err("assistant-team.bad_policy", i18n.Args{"kind": "digest", "name": t.Digest})
	}
	return nil
}

// allowsNew: harness policy name opens new execution conversations.
func (g *teamRegistry) allowsNew(name string) bool {
	return g.r.Resolve(name, teamadapt.Record{Intent: "chat"}).Allowed
}

type teamDecision struct {
	kind, routeID, reason string
	fallback              bool
}

// decide is reuse policy name's choice for delegation d over the front's routes.
func (g *teamRegistry) decide(name string, d teamDirective, routes []db.TeamRoute, hasLeader, allowNew bool) teamDecision {
	in := teamadapt.Record{Op: "delegate", Route: d.Route, Reuse: d.Reuse, Intent: d.Intent, Project: d.Project, TodoID: d.TodoID,
		HasLeader: hasLeader, AllowNew: allowNew}
	for _, r := range routes {
		in.Candidates = append(in.Candidates, teamadapt.Record{RouteID: r.ID, RouteKey: r.RouteKey, State: r.State, Readonly: teamRouteReadonly(r)})
	}
	out := g.r.Decide(name, in)
	return teamDecision{kind: out.Kind, routeID: out.RouteID, reason: out.Reason, fallback: out.Fallback}
}

func teamRouteReadonly(r db.TeamRoute) bool {
	var h struct {
		Readonly bool `json:"readonly"`
	}
	_ = json.Unmarshal(r.Harness, &h)
	return h.Readonly
}

type teamHarness struct {
	purpose, workspace, approval string
	readonly                     bool
}

// harness is harness policy name's carrier for a new execution conversation of d; false when it opens none.
// hasProject is whether d's project exists; Phase 1 knows no project directory or isolated workspace it could
// prepare, so a policy that needs one has to ask the owner.
func (g *teamRegistry) harness(name string, d teamDirective, hasProject bool) (teamHarness, bool) {
	out := g.r.Resolve(name, teamadapt.Record{Intent: d.Intent, HasProject: hasProject})
	if !out.Allowed {
		return teamHarness{}, false
	}
	return teamHarness{purpose: out.Purpose, workspace: out.Workspace, approval: out.Approval, readonly: out.Readonly}, true
}

type teamDigestOut struct {
	status, text string
	links        []string
	cut          bool
}

// digest is digest policy name's report of an execution reply.
func (g *teamRegistry) digest(name, routeKey, text, status string, links []string) teamDigestOut {
	out := g.r.Build(name, teamadapt.Record{RouteKey: routeKey, Text: text, Status: status, Links: links})
	return teamDigestOut{status: out.Status, text: out.Text, links: out.Links, cut: out.Truncated}
}
