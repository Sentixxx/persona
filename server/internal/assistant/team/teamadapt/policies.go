package teamadapt

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/assistant/team"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

type mainPolicy struct{}

func (mainPolicy) Decide(input Record) Record {
	route, routeErr := outcome.Unpack(team.ParseRoute(input.Route, true))
	reuse, reuseErr := outcome.Unpack(team.ParseReuse(cmp.Or(input.Reuse, "auto")))
	intent, intentErr := outcome.Unpack(team.ParseIntent(cmp.Or(input.Intent, "chat")))
	if routeErr != nil || reuseErr != nil || intentErr != nil || (input.Op != "" && input.Op != "delegate") {
		return Record{Kind: "reject", Reason: "invalid delegate directive"}
	}
	candidates := make([]team.Candidate, 0, len(input.Candidates))
	for _, candidate := range input.Candidates {
		parsed, failure := outcome.Unpack(team.ParseCandidate(candidate.RouteID, candidate.RouteKey, candidate.State, candidate.Readonly))
		if failure == nil {
			candidates = append(candidates, parsed)
		}
	}
	leader := team.LeaderAbsent()
	if input.HasLeader {
		leader = team.LeaderPresent()
	}
	layers := team.LayersDisabled()
	if input.AllowNew {
		layers = team.LayersEnabled()
	}
	var result selection
	team.Decide(route, reuse, intent, team.NewRoutes(candidates, leader, layers)).Accept(&result)
	return result.record
}

type selection struct{ record Record }

func (result *selection) VisitReuse(id team.RouteID) {
	result.record = Record{Kind: "reuse", RouteID: id.Wire(), Reason: "route is idle"}
}

func (result *selection) VisitQueue(id team.RouteID) {
	result.record = Record{Kind: "queue", RouteID: id.Wire(), Reason: "route is busy or starting"}
}

func (result *selection) VisitMissingRoute() {
	result.record = Record{Kind: "reject", Reason: "requested route is missing, closed or broken"}
}

func (result *selection) VisitMissingMain() {
	result.record = Record{Kind: "reject", Reason: "main route missing"}
}

func (result *selection) VisitBindLeader() {
	result.record = Record{Kind: "new", Reason: "bind the existing project leader"}
}

func (result *selection) VisitMissingLeader() {
	result.record = Record{Kind: "reject", Reason: "create the project and its leader first"}
}

func (result *selection) VisitDisabled() {
	result.record = Record{Kind: "reject", Reason: "new execution layers are disabled"}
}

func (result *selection) VisitRequestedLayer() {
	result.record = Record{Kind: "new", Reason: "new execution layer requested"}
}

func (result *selection) VisitNoMatch() {
	result.record = Record{Kind: "new", Reason: "no compatible route"}
}

type offPolicy struct{}
type defaultHarness struct{}
type harnessSettings struct{ record Record }

func (offPolicy) Resolve(Record) (Record, bool) {
	var off team.Harness
	var settings harnessSettings
	off.Accept(&settings)
	return settings.record, false
}

func (defaultHarness) Resolve(input Record) (Record, bool) {
	intent, failure := outcome.Unpack(team.ParseIntent(input.Intent))
	if failure != nil {
		return Record{Reason: "unknown intent"}, false
	}
	var settings harnessSettings
	team.Resolve(intent, team.ParseTarget(input.HasProject, input.HasDirectory), team.LayersEnabled()).Accept(&settings)
	return settings.record, true
}

func (settings *harnessSettings) VisitOff() {
	settings.record = Record{Reason: "new execution layers are disabled"}
}

func (settings *harnessSettings) VisitReadExisting() {
	settings.record = Record{Purpose: "assistant.main", Workspace: "existing", Readonly: true, Approval: "auto"}
}

func (settings *harnessSettings) VisitReadScratch() {
	settings.record = Record{Purpose: "assistant.main", Workspace: "scratch", Readonly: true, Approval: "auto"}
}

func (settings *harnessSettings) VisitWriteIsolated() {
	settings.record = Record{Purpose: "project", Workspace: "new", Approval: "auto"}
}

func (settings *harnessSettings) VisitWriteScratch() {
	settings.record = Record{Purpose: "project", Workspace: "scratch", Approval: "confirm"}
}

func (settings *harnessSettings) VisitDeployExisting() {
	settings.record = Record{Purpose: "deploy", Workspace: "existing", Approval: "confirm"}
}

func (settings *harnessSettings) VisitDeployWithoutDirectory() {
	settings.record = Record{Purpose: "deploy", Workspace: "none", Approval: "confirm"}
}
