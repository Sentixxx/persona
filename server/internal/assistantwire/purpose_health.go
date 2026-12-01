package assistantwire

import "time"

// PurposeCircuitState is the sliding-window circuit breaker state of a background API model purpose tuple.
type PurposeCircuitState string

const (
	PurposeCircuitClosed   PurposeCircuitState = "closed"
	PurposeCircuitOpen     PurposeCircuitState = "open"
	PurposeCircuitHalfOpen PurposeCircuitState = "half_open"
)

// Valid reports whether s is a supported circuit breaker state.
func (s PurposeCircuitState) Valid() bool {
	switch s {
	case PurposeCircuitClosed, PurposeCircuitOpen, PurposeCircuitHalfOpen:
		return true
	default:
		return false
	}
}

// PurposeFallbackBinding names one explicitly configured direct-API fallback provider/model for a background purpose.
type PurposeFallbackBinding struct {
	Provider string `json:"provider"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

// PurposeModelHealth is the read-only health snapshot of one (purpose, provider, model) circuit breaker.
type PurposeModelHealth struct {
	Purpose        string              `json:"purpose"`
	Provider       string              `json:"provider"`
	Model          string              `json:"model,omitempty"`
	State          PurposeCircuitState `json:"state"`
	WindowCalls    int                 `json:"window_calls"`
	WindowFailures int                 `json:"window_failures"`
	FailureRate    float64             `json:"failure_rate"`
	TotalCalls     int64               `json:"total_calls"`
	TotalFailures  int64               `json:"total_failures"`
	TripCount      int                 `json:"trip_count,omitempty"`
	FallbackRoutes int64               `json:"fallback_routes,omitempty"`
	ActiveFallback string              `json:"active_fallback,omitempty"`
	LastFailure    string              `json:"last_failure,omitempty"`
	OpenedAt       time.Time           `json:"opened_at,omitzero"`
	OpenUntil      time.Time           `json:"open_until,omitzero"`
	RecoveredAt    time.Time           `json:"recovered_at,omitzero"`
}

// PurposeHealthAlert is a deduplicated operational alert emitted when a background purpose trips or stays degraded.
type PurposeHealthAlert struct {
	Purpose        string              `json:"purpose"`
	Provider       string              `json:"provider"`
	Model          string              `json:"model,omitempty"`
	State          PurposeCircuitState `json:"state"`
	WindowCalls    int                 `json:"window_calls"`
	WindowFailures int                 `json:"window_failures"`
	FailureRate    float64             `json:"failure_rate"`
	Fallback       string              `json:"fallback,omitempty"`
	LastFailure    string              `json:"last_failure,omitempty"`
	At             time.Time           `json:"at"`
	Suppressed     int                 `json:"suppressed,omitempty"`
}

// PurposeHealthResponse is the named response payload for GET /api/v1/model-config/health.
type PurposeHealthResponse struct {
	Records   []PurposeModelHealth                `json:"records"`
	Alerts    []PurposeHealthAlert                `json:"alerts"`
	Fallbacks map[string][]PurposeFallbackBinding `json:"fallbacks"`
}

// PurposeFallbacksRequest is the named request payload for PUT /api/v1/model-config/purpose-fallbacks.
type PurposeFallbacksRequest struct {
	Fallbacks map[string][]PurposeFallbackBinding `json:"fallbacks"`
}

// PurposeFallbacksResponse is the named response payload for PUT /api/v1/model-config/purpose-fallbacks.
type PurposeFallbacksResponse struct {
	Fallbacks map[string][]PurposeFallbackBinding `json:"fallbacks"`
}
