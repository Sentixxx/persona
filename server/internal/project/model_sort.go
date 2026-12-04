package project

import "github.com/nwverse/persona/server/internal/domainkit/outcome"

// ModelThresholds determines whether a model's choice can be filed or needs owner review.
// The zero ModelThresholds is unset and permits no model filing.
type ModelThresholds struct {
	suggest Confidence
	assign  Confidence
}

// NewModelThresholds requires the suggestion floor to be below the automatic filing floor.
func NewModelThresholds(suggest, assign Confidence) (out outcome.Of[ModelThresholds, Fail]) {
	if suggest.confidence >= assign.confidence {
		return out.Err(invalidPart("project.invalid_model_thresholds", "thresholds"))
	}
	return out.Ok(ModelThresholds{suggest: suggest, assign: assign})
}

// ClassifyModelScore returns the filing state for a model that named a candidate.
func ClassifyModelScore(thresholds ModelThresholds, score Confidence) State {
	switch {
	case thresholds == (ModelThresholds{}):
		return StateUnassigned()
	case score.confidence >= thresholds.assign.confidence:
		return StateAssigned()
	case score.confidence >= thresholds.suggest.confidence:
		return StateSuggested()
	default:
		return StateUnassigned()
	}
}
