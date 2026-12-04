package projectadapt

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/project"
)

// ModelThresholds validates the settings at the boundary.
func ModelThresholds(suggest, assign float64) (project.ModelThresholds, error) {
	var d decoder
	low := read(&d, project.ParseConfidence(suggest))
	high := read(&d, project.ParseConfidence(assign))
	thresholds := read(&d, project.NewModelThresholds(low, high))
	return thresholds, d.err
}

// ProposeModelFiling converts a validated model choice to a normal filing proposal.
func ProposeModelFiling(thresholds project.ModelThresholds, id assistantwire.ProjectID, score float64, reason string) assistantwire.ProjectAssignment {
	a := assistantwire.ProjectAssignment{State: "unassigned", Source: "model"}
	var d decoder
	confidence := read(&d, project.ParseConfidence(score))
	state := project.ClassifyModelScore(thresholds, confidence)
	if d.err == nil && id != "" && state != project.StateUnassigned() {
		state.Accept(stateWriter{into: &a.State})
		a.ProjectID, a.Confidence, a.Reason = id, score, reason
	}
	return a
}
