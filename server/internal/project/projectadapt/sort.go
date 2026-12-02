package projectadapt

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/project"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// ProposeSort proposes the deterministic filing. The store still decides
// whether to write it, with the current row protected by its subject lock.
func ProposeSort(projects []assistantwire.ProjectRecord, in assistantwire.ProjectSortInput) assistantwire.ProjectAssignment {
	var matches []project.SortMatch
	for _, p := range projects {
		if p.Status != "active" {
			continue
		}
		var dec decoder
		id := read(&dec, project.ParseProjectID(string(p.ID)))
		if dec.err != nil {
			continue
		}
		switch {
		case p.ID == in.Root:
			matches = append(matches, project.RootProjectMatch(id))
		case slices.Contains(in.Todos, p.ID):
			matches = append(matches, project.TodoProjectMatch(id))
		case in.Master != "" && string(p.MasterDirectionID) == in.Master:
			matches = append(matches, project.MasterProjectMatch(id))
		case slices.Contains(in.Bindings, p.ID):
			matches = append(matches, project.BoundProjectMatch(id))
		default:
			matches = append(matches, ruleMatches(id, p.Signals, in)...)
		}
	}
	w := sortWriter{assignment: assistantwire.ProjectAssignment{
		State: "unassigned", Source: "rule", Reason: "no matching project", UpdatedAt: in.At,
	}}
	project.NewSortMatches(matches).Accept(&w)
	return w.assignment
}

func ruleMatches(id project.ProjectID, rules assistantwire.ProjectSignals, in assistantwire.ProjectSortInput) []project.SortMatch {
	var out []project.SortMatch
	priority := project.ParseSignalPriority(rules.Priority)
	add := func(scoped bool, length int) {
		out = append(out, project.RuleProjectMatch(id, project.ParseSortRank(priority, scoped, length)))
	}
	for _, repo := range rules.Repos {
		if slices.ContainsFunc(in.Repos, func(candidate string) bool { return sameRepository(repo, candidate) }) {
			add(false, len(repo))
		}
	}
	if in.Kind == "session" && in.Folder != "" {
		for _, folder := range rules.Folders {
			scoped := folder.MachineID != "*"
			if (!scoped || string(folder.MachineID) == in.Machine) &&
				proto.DirPatternMatchedOn(in.Folder, in.Home, in.HomeReal, []string{folder.Pattern}) != "" {
				add(scoped, len(folder.Pattern))
			}
		}
	}
	if in.Kind == "todo" || in.Kind == "inbox_item" {
		for _, keyword := range rules.Keywords {
			if project.ParseKeywordMatch(in.Title, keyword).Wire() {
				add(false, len(keyword))
			}
		}
	}
	return out
}

func sameRepository(rule, subject string) bool {
	if subject == "" {
		return false
	}
	if strings.TrimRight(rule, "/") == strings.TrimRight(subject, "/") {
		return true
	}
	left, err := repositorywire.ParseReference(rule)
	if err != nil {
		return false
	}
	right, err := repositorywire.ParseReference(subject)
	return err == nil && left.CanonicalURL == right.CanonicalURL
}

type sortWriter struct {
	assignment assistantwire.ProjectAssignment
}

func (w *sortWriter) VisitSortMatch(source project.Source, projects project.ProjectCandidates) {
	projects.Accept(candidateWriter{into: &w.assignment.Candidates})
	source.Accept(sourceWriter{into: &w.assignment.Source})
	switch w.assignment.Source {
	case "parent_inherit":
		w.assignment.Reason = "inherited from the session tree or project master"
	case "todo_link":
		w.assignment.Reason = "matched a linked to-do"
	case "explicit_binding":
		w.assignment.Reason = "matched an exact external binding"
	case "rule":
		w.assignment.Reason = "matched a project signal"
	}
	if len(w.assignment.Candidates) == 1 {
		w.assignment.State = "assigned"
		w.assignment.ProjectID = w.assignment.Candidates[0]
		w.assignment.Candidates = nil
		w.assignment.Confidence = 1
	}
}

// ApplySort skips an empty result for a subject that has never been filed.
func ApplySort(current *assistantwire.ProjectAssignment, proposed assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error) {
	if current == nil && proposed.ProjectID == "" && len(proposed.Candidates) == 0 {
		return assistantwire.ProjectAssignmentChange{}, nil
	}
	return Apply(current, proposed)
}
