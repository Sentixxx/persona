package selfcheck

import (
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// WorkerInterval is one bounded active-worker interval [start, end) for sweep-line concurrency calculation.
type WorkerInterval struct {
	start time.Time
	end   time.Time
}

// NewWorkerInterval constructs an encapsulated [start, end) worker interval.
func NewWorkerInterval(start, end time.Time) WorkerInterval {
	return WorkerInterval{start: start, end: end}
}

// AppendBloatRecommendation appends at most one localized SelfCheckRecInstructionBloat recommendation
// listing up to Top 3 bloated items when WarnCount > 0 or CriticalCount > 0.
func AppendBloatRecommendation(
	lang i18n.Lang,
	recs []assistantwire.SelfCheckRecommendation,
	bloat *assistantwire.SelfCheckInstructionBloat,
) []assistantwire.SelfCheckRecommendation {
	if bloat == nil || (bloat.WarnCount == 0 && bloat.CriticalCount == 0) {
		return recs
	}
	var top []assistantwire.SelfCheckBloatItem
	for _, it := range bloat.Items {
		if it.Severity != assistantwire.SelfCheckBloatCritical && it.Severity != assistantwire.SelfCheckBloatWarn {
			continue
		}
		top = append(top, it)
		if len(top) >= BloatTopRecLimit {
			break
		}
	}
	if len(top) == 0 {
		return recs
	}
	sep := i18n.T(lang, "assistant-self_check.list_sep")
	formatted := make([]string, 0, len(top))
	for _, it := range top {
		kib := strconv.FormatFloat(float64(it.Bytes)/1024.0, 'f', 1, 64)
		if it.Lines > 0 {
			formatted = append(formatted, i18n.T(lang, "assistant-self_check.bloat_item", i18n.Args{
				"target": it.Target, "kib": kib, "lines": it.Lines,
			}))
		} else {
			formatted = append(formatted, i18n.T(lang, "assistant-self_check.bloat_item_bytes_only", i18n.Args{
				"target": it.Target, "kib": kib,
			}))
		}
	}
	totalBloated := bloat.WarnCount + bloat.CriticalCount
	return append(recs, assistantwire.SelfCheckRecommendation{
		Code:   assistantwire.SelfCheckRecInstructionBloat,
		Target: top[0].Target,
		Count:  totalBloated,
		Message: i18n.T(lang, "assistant-self_check.rec_instruction_bloat", i18n.Args{
			"count": totalBloated,
			"items": strings.Join(formatted, sep),
		}),
	})
}

// RenderEfficiencyLine skips missing, unknown or empty efficiency measurements.
func RenderEfficiencyLine(lang i18n.Lang, tp *assistantwire.SelfCheckThroughput) string {
	if tp == nil || !HasEfficiencyDisplay(tp.Efficiency) {
		return ""
	}
	eff := tp.Efficiency
	var parts []string
	if eff.TodosCompleted24h > 0 || eff.TodosCompleted7d > 0 || eff.PRDeliverables24h > 0 || eff.PRDeliverables7d > 0 {
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_todos", i18n.Args{
			"todos_24h": eff.TodosCompleted24h,
			"prs_24h":   eff.PRDeliverables24h,
			"todos_7d":  eff.TodosCompleted7d,
			"prs_7d":    eff.PRDeliverables7d,
		}))
	}
	if eff.TokensPerCompletedTodo7d > 0 {
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_tokens", i18n.Args{
			"tokens": FormatCompactTokens(eff.TokensPerCompletedTodo7d),
		}))
	}
	reviewDecided := eff.AutoReviewClean7d + eff.AutoReviewBlocking7d
	switch {
	case eff.AutoReviewUnknown:
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_review_unknown"))
	case reviewDecided > 0 && eff.AutoReviewFailed7d > 0:
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_autoreview_failed", i18n.Args{
			"clean":    eff.AutoReviewClean7d,
			"blocking": eff.AutoReviewBlocking7d,
			"failed":   eff.AutoReviewFailed7d,
			"rate":     Percent(eff.AutoReviewCleanRate7d),
		}))
	case reviewDecided > 0:
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_autoreview", i18n.Args{
			"clean":    eff.AutoReviewClean7d,
			"blocking": eff.AutoReviewBlocking7d,
			"rate":     Percent(eff.AutoReviewCleanRate7d),
		}))
	case eff.AutoReviewFailed7d > 0:
		parts = append(parts, i18n.T(lang, "assistant-self_check.efficiency_autoreview_only_failed", i18n.Args{
			"failed": eff.AutoReviewFailed7d,
		}))
	}
	if len(parts) == 0 {
		return ""
	}
	return i18n.T(lang, "assistant-self_check.efficiency_line", i18n.Args{
		"parts": strings.Join(parts, " · "),
	})
}

// PeakConcurrentIntervals treats touching half-open intervals as disjoint.
func PeakConcurrentIntervals(intervals []WorkerInterval, winStart, winEnd time.Time) int {
	if !winStart.Before(winEnd) || len(intervals) == 0 {
		return 0
	}
	type sweepPoint struct {
		at    time.Time
		delta int
	}
	pts := make([]sweepPoint, 0, len(intervals)*2)
	for _, iv := range intervals {
		s, e := iv.start, iv.end
		if s.Before(winStart) {
			s = winStart
		}
		if e.After(winEnd) {
			e = winEnd
		}
		if !s.Before(e) {
			continue
		}
		pts = append(pts, sweepPoint{at: s, delta: 1}, sweepPoint{at: e, delta: -1})
	}
	if len(pts) == 0 {
		return 0
	}
	slices.SortFunc(pts, func(a, b sweepPoint) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return cmp.Compare(a.delta, b.delta)
	})
	cur, peak := 0, 0
	for _, p := range pts {
		cur += p.delta
		if cur > peak {
			peak = cur
		}
	}
	return peak
}

// FinalizeDayNightSplit fills NightTurnRatio and NightTokenRatio safely with zero-denominator protection.
func FinalizeDayNightSplit(s *assistantwire.SelfCheckDayNightSplit) {
	s.NightTurnRatio = FiniteRatio(s.NightTurns, s.DayTurns+s.NightTurns)
	s.NightTokenRatio = FiniteRatio(s.NightTokens, s.DayTokens+s.NightTokens)
}

// NormalizeMachineID trims id and replaces blank values with "unknown".
func NormalizeMachineID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "unknown"
	}
	return id
}

// NormalizeEngine trims and lowercases an agent engine name, returning "unknown" when blank.
func NormalizeEngine(agent string) string {
	engine := strings.ToLower(strings.TrimSpace(agent))
	if engine == "" {
		return "unknown"
	}
	return engine
}

// InclusiveUntil subtracts 1µs from until while staying >= since for inclusive Postgres <= bounds.
func InclusiveUntil(since, until time.Time) time.Time {
	inclusive := until.Add(-time.Microsecond)
	if inclusive.Before(since) {
		return since
	}
	return inclusive
}

// WorkEventInt extracts a non-negative integer count from a session_work_events detail map.
func WorkEventInt(detail map[string]any, key string) int {
	if detail == nil {
		return 0
	}
	switch v := detail[key].(type) {
	case int:
		return max(v, 0)
	case int64:
		return max(int(v), 0)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return 0
		}
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return int(n)
		}
	}
	return 0
}

// FiniteRatio returns num/den as a finite float64, strictly 0 when den <= 0 or num <= 0.
func FiniteRatio(num, den int64) float64 {
	if den <= 0 || num <= 0 {
		return 0
	}
	r := float64(num) / float64(den)
	if math.IsNaN(r) || math.IsInf(r, 0) {
		return 0
	}
	return r
}

// FiniteRatePer1k returns num*1000/den as a finite float64, strictly 0 when den <= 0 or num <= 0.
func FiniteRatePer1k(num int, den int64) float64 {
	if den <= 0 || num <= 0 {
		return 0
	}
	r := float64(num) * 1000.0 / float64(den)
	if math.IsNaN(r) || math.IsInf(r, 0) {
		return 0
	}
	return r
}

// Percent formats ratio r in [0,1] as a concise percentage string (e.g. "25%", "66.7%").
func Percent(r float64) string {
	return strings.TrimSuffix(strings.TrimSuffix(strconv.FormatFloat(r*100, 'f', 1, 64), "0"), ".") + "%"
}

// BuildThroughputUsageBounds constructs strictly increasing microsecond-aligned span boundaries over
// [win7dStart, until] aligned to local clock hours and sub-hour night-window boundaries (startMin, endMin)
// in loc, explicitly split at win24hStart so every span has uniform day/night and 24h/7d membership.
func BuildThroughputUsageBounds(win7dStart, win24hStart, until time.Time, loc *time.Location, startMin, endMin int) []time.Time {
	if loc == nil {
		loc = time.UTC
	}
	win7dStart = win7dStart.UTC().Truncate(time.Microsecond)
	win24hStart = win24hStart.UTC().Truncate(time.Microsecond)
	until = until.UTC().Truncate(time.Microsecond)
	if !win7dStart.Before(until) {
		return nil
	}
	bounds := make([]time.Time, 0, 7*24+20)
	bounds = append(bounds, win7dStart)
	added24h := !win24hStart.After(win7dStart) || !win24hStart.Before(until)

	cur := win7dStart
	for cur.Before(until) {
		next := NextThroughputBoundary(cur, loc, startMin, endMin)
		if !next.After(cur) {
			next = cur.Add(time.Hour)
		}
		next = next.UTC().Truncate(time.Microsecond)
		if !next.After(cur) {
			next = cur.Add(time.Microsecond)
		}
		if !added24h && !win24hStart.After(next) {
			if win24hStart.After(cur) && win24hStart.Before(until) {
				bounds = append(bounds, win24hStart)
			}
			added24h = true
			if win24hStart.Equal(next) {
				cur = next
				continue
			}
		}
		if !next.Before(until) {
			break
		}
		bounds = append(bounds, next)
		cur = next
	}
	if !added24h && win24hStart.After(bounds[len(bounds)-1]) && win24hStart.Before(until) {
		bounds = append(bounds, win24hStart)
	}
	bounds = append(bounds, until)
	return bounds
}

// NextThroughputBoundary advances cur to the earliest local hour or sub-hour night-window boundary.
func NextThroughputBoundary(cur time.Time, loc *time.Location, startMin, endMin int) time.Time {
	next := NextLocalHourBoundary(cur, loc)
	local := cur.In(loc)
	curHour := local.Hour()
	curMin := local.Minute()
	for _, targetMin := range [2]int{startMin, endMin} {
		tm := targetMin % 60
		if tm == 0 || targetMin/60 != curHour || tm <= curMin {
			continue
		}
		cand := cur.Add(
			time.Duration(tm-curMin)*time.Minute -
				time.Duration(local.Second())*time.Second -
				time.Duration(local.Nanosecond()),
		).UTC().Truncate(time.Microsecond)
		if !cand.After(cur) || !cand.Before(next) {
			continue
		}
		cl := cand.In(loc)
		if cl.Hour()*60+cl.Minute() == targetMin {
			next = cand
		}
	}
	return next
}

// NextLocalHourBoundary advances cur to the next whole local clock hour in loc (handling sub-hour DST shifts).
func NextLocalHourBoundary(cur time.Time, loc *time.Location) time.Time {
	local := cur.In(loc)
	rem := time.Hour -
		time.Duration(local.Minute())*time.Minute -
		time.Duration(local.Second())*time.Second -
		time.Duration(local.Nanosecond())
	if rem <= 0 {
		rem = time.Hour
	}
	next := cur.Add(rem)
	nl := next.In(loc)
	if nl.Minute() != 0 || nl.Second() != 0 || nl.Nanosecond() != 0 {
		back := time.Duration(nl.Minute())*time.Minute +
			time.Duration(nl.Second())*time.Second +
			time.Duration(nl.Nanosecond())
		if cand := next.Add(-back); cand.After(cur) {
			next = cand
		}
	}
	return next
}
