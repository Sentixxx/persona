// Package compactload evaluates the context evidence used by main-chat compaction.
//
//persona:layer library
package compactload

import (
	"time"

	"github.com/nwverse/persona/server/internal/transcript"
)

// Plausible reports a usable request-token count for the model window.
func Plausible(tokens, contextWindow int) bool {
	if tokens <= 0 {
		return false
	}
	if contextWindow > transcript.MaxContextTokens {
		return tokens <= contextWindow
	}
	return transcript.PlausibleContext(tokens, 0)
}

// smallerPositive uses the smaller known window, or the only known one.
func smallerPositive(a, b int) int {
	switch {
	case a > 0 && b > 0:
		return min(a, b)
	case a > 0:
		return a
	case b > 0:
		return b
	default:
		return 0
	}
}

// Threshold retains the configured idle-token override and the smaller-window ratio.
func Threshold(saved *int, mainWindow, contextWindow int) int {
	if saved != nil && *saved >= 10000 && *saved <= 10000000 {
		return *saved
	}
	effective := smallerPositive(contextWindow, mainWindow)
	if effective <= 0 {
		return 0
	}
	return effective * 3 / 4
}

// Evidence distinguishes a request sample from opaque session revisions or repeated token counts.
func Evidence(tokens, window int, sample, input, compacted time.Time) (plausible, stale bool) {
	plausible = Plausible(tokens, window)
	stale = plausible && !sample.IsZero() && (sample.Before(input) || sample.Before(compacted))
	return
}

// ContextWindow uses the last known model window when the current row omits it.
func ContextWindow(previous, current int) int {
	if current > 0 {
		return current
	}
	return previous
}

// ContextTokens preserves valid previous request usage across omitted or implausible current samples.
func ContextTokens(previous, previousWindow, current, window int) int {
	if current > 0 && Plausible(current, ContextWindow(previousWindow, window)) {
		return current
	}
	return previous
}
