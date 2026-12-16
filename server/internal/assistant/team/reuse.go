package team

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// RouteID identifies a particular session binding. The zero RouteID is invalid.
type RouteID struct{ routeID string }

func (id RouteID) Wire() string { return id.routeID }

type routeKey struct{ routeKey string }
type activity struct{ activity string }
type access struct{ access uint8 }

func readOnly() access { return access{1} }

// Candidate is a snapshot of one bound session. The zero Candidate is invalid.
type Candidate struct {
	id     RouteID
	key    routeKey
	state  activity
	access access
}

// ParseCandidate refuses unknown states instead of treating them as idle.
func ParseCandidate(id, key, state string, readonly bool) (out outcome.Of[Candidate, Fail]) {
	if strings.TrimSpace(id) == "" {
		return out.Err(invalidField("routeID"))
	}
	switch state {
	case "starting", "busy", "idle", "closed", "broken":
	default:
		return out.Err(invalidField("activity"))
	}
	candidate := Candidate{id: RouteID{id}, key: routeKey{key}, state: activity{state}}
	if readonly {
		candidate.access = readOnly()
	}
	return out.Ok(candidate)
}

// Leader is the resolved project leader's presence. The zero Leader is absent.
type Leader struct{ leader uint8 }

func LeaderAbsent() Leader  { return Leader{} }
func LeaderPresent() Leader { return Leader{1} }

// Layers controls creation of new execution layers. The zero Layers is disabled.
type Layers struct{ layers uint8 }

func LayersDisabled() Layers { return Layers{} }
func LayersEnabled() Layers  { return Layers{1} }

// Routes holds the manager's candidates in preference order. The zero Routes is an empty snapshot.
type Routes struct {
	candidates []Candidate
	leader     Leader
	layers     Layers
}

func NewRoutes(candidates []Candidate, leader Leader, layers Layers) Routes {
	for _, candidate := range candidates {
		if candidate == (Candidate{}) {
			defect.Raise("team.NewRoutes", "the zero Candidate")
		}
	}
	return Routes{candidates: slices.Clone(candidates), leader: leader, layers: layers}
}

// Selection is the first applicable routing decision. The zero Selection is nil.
type Selection interface {
	Accept(SelectionVisitor)
	selection()
}

type SelectionVisitor interface {
	VisitReuse(RouteID)
	VisitQueue(RouteID)
	VisitMissingRoute()
	VisitMissingMain()
	VisitBindLeader()
	VisitMissingLeader()
	VisitDisabled()
	VisitRequestedLayer()
	VisitNoMatch()
}

type bound struct{ candidate Candidate }
type unbound struct{ reason uint8 }

func (bound) selection()   {}
func (unbound) selection() {}

const (
	missingRoute = iota + 1
	missingMain
	bindLeader
	missingLeader
	disabled
	requestedLayer
	noMatch
)

func (selected bound) Accept(visitor SelectionVisitor) {
	if selected.candidate.state.activity == "idle" {
		visitor.VisitReuse(selected.candidate.id)
	} else {
		visitor.VisitQueue(selected.candidate.id)
	}
}

func (selected unbound) Accept(visitor SelectionVisitor) {
	switch selected.reason {
	case missingRoute:
		visitor.VisitMissingRoute()
	case missingMain:
		visitor.VisitMissingMain()
	case bindLeader:
		visitor.VisitBindLeader()
	case missingLeader:
		visitor.VisitMissingLeader()
	case disabled:
		visitor.VisitDisabled()
	case requestedLayer:
		visitor.VisitRequestedLayer()
	case noMatch:
		visitor.VisitNoMatch()
	default:
		defect.Raise("team.unbound.Accept", "unknown selection")
	}
}

// Decide gives an explicit binding priority over the route key. Main and project routes
// always point to existing sessions, even when a directive requests a new layer.
func Decide(destination Route, mode Reuse, work Intent, routes Routes) Selection {
	if destination == (Route{}) || mode == (Reuse{}) || work == (Intent{}) {
		defect.Raise("team.Decide", "missing routing input")
	}
	explicit, pinned := strings.CutPrefix(mode.reuse, "route:")
	main := destination.route == "main"
	project := strings.HasPrefix(destination.route, "project:")
	custom := !main && !project
	if !pinned && custom {
		if routes.layers == LayersDisabled() {
			return unbound{disabled}
		}
		if mode.reuse == "new" {
			return unbound{requestedLayer}
		}
	}
	for _, candidate := range routes.candidates {
		if candidate.state.activity == "closed" || candidate.state.activity == "broken" {
			continue
		}
		if pinned {
			if candidate.id.routeID == explicit {
				return bound{candidate}
			}
			continue
		}
		if custom && work.intent == "write" && candidate.access == readOnly() {
			continue
		}
		if candidate.key.routeKey == destination.route {
			return bound{candidate}
		}
	}
	switch {
	case pinned:
		return unbound{missingRoute}
	case main:
		return unbound{missingMain}
	case project && routes.leader == LeaderPresent():
		return unbound{bindLeader}
	case project:
		return unbound{missingLeader}
	default:
		return unbound{noMatch}
	}
}
