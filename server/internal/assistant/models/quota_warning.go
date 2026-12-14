// Package models prepares quota warnings for model profile planning.
//
//persona:layer library
package models

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func CanonicalHeadroomProvider(provider string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "agy" {
		return "antigravity"
	}
	return provider
}

func QuotaWarningAccounts(accounts []proto.UsageAccount) []proto.UsageAccount {
	out := slices.Clone(accounts)
	for index, account := range out {
		if CanonicalHeadroomProvider(account.Provider) != "antigravity" {
			continue
		}
		out[index].Windows = slices.Clone(account.Windows)
		for position, window := range account.Windows {
			if strings.EqualFold(strings.TrimSpace(window.Model), "Third-party") {
				out[index].Windows[position].Model = "Claude and GPT models"
			}
		}
	}
	return out
}

type QuotaHeadroom interface {
	ExhaustedHeadroom() (percent float64, recoversAt *time.Time, ok bool)
	ObservedWindow() (used, deficit float64, ok bool)
}

// BuildProfileQuotaWarning is the quota warning model_profiles_list and model_profile_get show for a tier candidate
// whose known, fresh headroom is at or below zero.
// The observed use comes from the account that recovers first (the same one as recovers_at), and only from a usage
// window: the gateway inventory and capacity fallbacks report capacity without inventing a use.
func BuildProfileQuotaWarning(launcher, model string, ordered bool, headroom QuotaHeadroom, now time.Time) (assistantwire.ProfileQuotaWarning, bool) {
	percent, recoversAt, exhausted := headroom.ExhaustedHeadroom()
	if !exhausted {
		return assistantwire.ProfileQuotaWarning{}, false
	}
	w := assistantwire.ProfileQuotaWarning{Launcher: launcher, Model: model, Percent: percent, Basis: assistantwire.QuotaWarningBasisCapacity}
	if recoversAt != nil && recoversAt.After(now) {
		w.RecoversAt = recoversAt.UTC().Format(time.RFC3339Nano)
	}
	observed, deficit, ok := headroom.ObservedWindow()
	if !ok {
		return w, true
	}
	used, remaining := roundTenth(observed), roundTenth(max(0, 100-observed))
	w.UsedPercent, w.RemainingPercent = &used, &remaining
	if ordered {
		w.Basis = assistantwire.QuotaWarningBasisReserve
		return w, true
	}
	deficit = roundTenth(deficit)
	w.Basis, w.PaceDeficitPP = assistantwire.QuotaWarningBasisPace, &deficit
	return w, true
}

// roundTenth rounds a percentage to one decimal place.
func roundTenth(v float64) float64 { return math.Round(v*10) / 10 }
