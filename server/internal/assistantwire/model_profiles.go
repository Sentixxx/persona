package assistantwire

// ProfileQuotaWarning is one tier candidate with no dispatch headroom left, as model_profiles_list and
// model_profile_get show it in quota_warnings (docs/assistant/model-profiles.md). Percent is the dispatch headroom
// under the tier's policy, not the quota left on the account: Basis says what it measures, and UsedPercent,
// RemainingPercent and PaceDeficitPP, present only when a usage window reported them, say how much the account has
// actually used.
type ProfileQuotaWarning struct {
	Launcher   string  `json:"launcher"`
	Model      string  `json:"model,omitempty"`
	Percent    float64 `json:"percent"`
	RecoversAt string  `json:"recovers_at,omitempty"`
	// Basis is pace_headroom or reserve_headroom from a usage window, or capacity from a gateway's account list.
	Basis            string   `json:"basis,omitempty"`
	UsedPercent      *float64 `json:"used_percent,omitempty"`
	RemainingPercent *float64 `json:"remaining_percent,omitempty"`
	// PaceDeficitPP is how many percentage points use runs ahead of the pace line (pace_headroom only).
	PaceDeficitPP *float64 `json:"pace_deficit_pp,omitempty"`
}

// The bases of a ProfileQuotaWarning.
const (
	QuotaWarningBasisPace     = "pace_headroom"
	QuotaWarningBasisReserve  = "reserve_headroom"
	QuotaWarningBasisCapacity = "capacity"
)
