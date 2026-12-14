package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Daily interruption & stagnation self-check summary (read-only aggregation over trailing 24h).
//
// Reuses confirmation_metrics.go, card_ledger (card_layers.go), model_usage.go, purpose_circuit.go,
// standing_authorizations.go, sent_as_user audit rows, and open supervised todos to answer three factual
// operational questions:
//   1. How many times did the human intervene in the last 24h, and why?
//   2. Which approval type, background model purpose, or stalled task repeated/failed the most?
//   3. What concrete rule or config action is recommended (strictly factual, never suggesting send-as-user or 1:1 DM auto-approval)?

const (
	selfCheckDefaultHours    = 24
	selfCheckMaxHours        = 168
	selfCheckTopLimit        = 5
	selfCheckBotRepeatMin    = 2
	selfCheckRecMaxPerBucket = 3
)

type selfCheckSentAsUserArchiveStore interface {
	SentAsUsersForArchive(ctx context.Context, connector string, since, until time.Time) ([]db.SentAsUser, error)
}

type botRuleCandidate struct {
	channel  string
	target   string
	scenario string
	count    int
}

func toSelfCheckApprovalKind(kind string) assistantwire.SelfCheckApprovalKind {
	switch kind {
	case proto.IxQuestion:
		return assistantwire.SelfCheckApprovalQuestion
	case proto.IxPermission:
		return assistantwire.SelfCheckApprovalPermission
	case proto.IxPlan:
		return assistantwire.SelfCheckApprovalPlan
	default:
		return assistantwire.SelfCheckApprovalOther
	}
}

func selfCheckScenarioLabel(lang i18n.Lang, scenario string) string {
	switch scenario {
	case "assistant_message", "inbox_reply":
		return i18n.T(lang, "assistant-outbound."+scenario)
	default:
		return scenario
	}
}

// selfCheckAt builds the read-only self-check summary over the trailing half-open window [since, until),
// including observational 24h/7d throughput metrics.
func (s *Service) selfCheckAt(ctx context.Context, now time.Time, loc *time.Location, lang i18n.Lang, windowHours int) assistantwire.SelfCheckReport {
	return s.selfCheckAtOpts(ctx, now, loc, lang, windowHours, true)
}

func (s *Service) selfCheckAtOpts(ctx context.Context, now time.Time, loc *time.Location, lang i18n.Lang, windowHours int, includeThroughput bool) assistantwire.SelfCheckReport {
	if loc == nil {
		loc = time.UTC
	}
	lang = lang.Or(s.lang(ctx))
	if windowHours <= 0 {
		windowHours = selfCheckDefaultHours
	}
	if windowHours > selfCheckMaxHours {
		windowHours = selfCheckMaxHours
	}
	// Align to Postgres timestamptz microsecond precision so half-open bounds and usage span
	// boundaries never collapse to duplicate timestamps on sub-microsecond instants.
	until := now.UTC().Truncate(time.Microsecond)
	since := until.Add(-time.Duration(windowHours) * time.Hour)

	rep := assistantwire.SelfCheckReport{
		WindowHours: windowHours,
		Since:       since,
		Until:       until,
		Language:    string(lang),
		Interventions: assistantwire.SelfCheckInterventions{
			ByCategory: []assistantwire.SelfCheckCategoryCount{},
		},
		Hotspots: assistantwire.SelfCheckHotspots{
			TopManualApprovals: []assistantwire.SelfCheckCategoryCount{},
			FailingPurposes:    []assistantwire.SelfCheckPurposeFailure{},
			StalledTasks: assistantwire.SelfCheckStalledSummary{
				Samples: []assistantwire.SelfCheckStalledTask{},
			},
		},
		Recommendations: []assistantwire.SelfCheckRecommendation{},
		Lines:           []string{},
	}

	nsCards, nsLoaded := s.collectSelfCheckInterventions(ctx, &rep, since, until, loc)
	rep.Hotspots.FailingPurposes = s.collectSelfCheckPurposes(ctx, until, windowHours)
	rep.Hotspots.StalledTasks = s.collectSelfCheckStalled(ctx, until)
	botCandidates := s.collectSelfCheckBotCandidates(ctx, since, until)
	rep.Recommendations = buildSelfCheckRecommendations(lang, &rep, botCandidates)
	if includeThroughput {
		reuse7d := nsLoaded && windowHours == selfCheckThroughputDays*24
		rep.Throughput = s.collectSelfCheckThroughput(ctx, until, loc, nsCards, reuse7d)
		auditCtx, cancel := context.WithTimeout(ctx, selfCheckThroughputTimeout)
		defer cancel()
		rep.InstructionBloat = collectSelfCheckInstructionBloat(auditCtx, s)
		rep.Recommendations = selfcheck.AppendBloatRecommendation(lang, rep.Recommendations, rep.InstructionBloat)
	}
	rep.Lines = renderSelfCheckLines(lang, rep)
	return rep
}

func (s *Service) collectSelfCheckInterventions(ctx context.Context, rep *assistantwire.SelfCheckReport, since, until time.Time, loc *time.Location) ([]db.NorthStarCard, bool) {
	// Postgres confirmation/north-star queries use inclusive <= $2 on microsecond timestamptz; subtract 1µs for [since, until).
	inclusiveUntil := until.Add(-time.Microsecond)
	if inclusiveUntil.Before(since) {
		inclusiveUntil = since
	}

	st := s.store()
	loaded := false
	var nsCards []db.NorthStarCard

	// Prefer NorthStarCards as the single source of truth so Manual/AutoAuthorized totals and ByCategory are computed
	// from the exact same probeDir-filtered half-open [since, until) card set.
	if nsStore, hasNS := st.(northStarStore); hasNS {
		cards, err := nsStore.NorthStarCards(ctx, since, inclusiveUntil)
		if err != nil {
			s.logf("self_check: north star cards: %v", err)
		} else {
			loaded = true
			nsCards = cards
			inWindow := func(t *time.Time) bool { return t != nil && !t.Before(since) && t.Before(until) }
			grouped := map[string]*assistantwire.SelfCheckCategoryCount{}
			for _, c := range cards {
				if probeDir(c.Cwd) {
					continue
				}
				manual := inWindow(c.UserNotifiedAt)
				auto := inWindow(c.AutoAuthorizedAt)
				if !manual && !auto {
					continue
				}
				cat := strings.TrimSpace(c.ToolName)
				if cat == "" {
					cat = cmp.Or(c.Kind, "unknown")
				}
				entry := grouped[cat]
				if entry == nil {
					entry = &assistantwire.SelfCheckCategoryCount{Category: cat, Kind: toSelfCheckApprovalKind(c.Kind)}
					grouped[cat] = entry
				}
				if manual {
					rep.Interventions.Manual++
					entry.Manual++
				}
				if auto {
					rep.Interventions.AutoAuthorized++
					entry.AutoAuthorized++
				}
			}
			byCat := make([]assistantwire.SelfCheckCategoryCount, 0, len(grouped))
			for _, entry := range grouped {
				byCat = append(byCat, *entry)
			}
			s.finalizeSelfCheckCategories(rep, byCat)
		}
	}

	if !loaded {
		confStore, hasConf := st.(confirmationStore)
		if !hasConf {
			rep.Interventions.Unknown = true
		} else {
			rows, err := confStore.ConfirmationCounts(ctx, since, inclusiveUntil)
			if err != nil {
				s.logf("self_check: confirmation counts: %v", err)
				rep.Interventions.Unknown = true
			} else {
				byKind := map[string]*assistantwire.SelfCheckCategoryCount{}
				for _, row := range rows {
					rep.Interventions.Manual += row.UserNotified
					rep.Interventions.AutoAuthorized += row.AutoAuthorized
					k := cmp.Or(row.Kind, "unknown")
					entry := byKind[k]
					if entry == nil {
						entry = &assistantwire.SelfCheckCategoryCount{Category: k, Kind: toSelfCheckApprovalKind(k)}
						byKind[k] = entry
					}
					entry.Manual += row.UserNotified
					entry.AutoAuthorized += row.AutoAuthorized
				}
				byCat := make([]assistantwire.SelfCheckCategoryCount, 0, len(byKind))
				for _, entry := range byKind {
					byCat = append(byCat, *entry)
				}
				s.finalizeSelfCheckCategories(rep, byCat)
			}
		}
	}

	// Card ledger counts across the local date(s) overlapping [since, until).
	daySet := map[string]bool{}
	endDay := dayStart(until.Add(-time.Nanosecond).In(loc))
	for d := dayStart(since.In(loc)); !d.After(endDay); d = d.AddDate(0, 0, 1) {
		daySet[d.Format(time.DateOnly)] = true
		if len(daySet) >= cardLedgerDays {
			break
		}
	}
	bugSources := map[string]int{}
	for day := range daySet {
		rows, ok := s.cardsOnChecked(ctx, day)
		if !ok {
			rep.Interventions.CardsUnknown = true
			rep.Interventions.CardsPushed = 0
			rep.Interventions.CardsHeld = 0
			rep.Interventions.CardBugs = 0
			rep.Interventions.TopCardBug = ""
			rep.Interventions.TopCardBugN = 0
			return nsCards, loaded
		}
		tally := tallyCards(rows)
		rep.Interventions.CardsPushed += tally.Total
		rep.Interventions.CardsHeld += tally.Held
		rep.Interventions.CardBugs += tally.ByKind[cardCatNone]
		for src, n := range tally.Bugs {
			bugSources[src] += n
		}
	}
	for src, n := range bugSources {
		if n > rep.Interventions.TopCardBugN || (n == rep.Interventions.TopCardBugN && (rep.Interventions.TopCardBug == "" || src < rep.Interventions.TopCardBug)) {
			rep.Interventions.TopCardBug = src
			rep.Interventions.TopCardBugN = n
		}
	}
	return nsCards, loaded
}

func (s *Service) finalizeSelfCheckCategories(rep *assistantwire.SelfCheckReport, byCat []assistantwire.SelfCheckCategoryCount) {
	if total := rep.Interventions.Manual + rep.Interventions.AutoAuthorized; total > 0 {
		rep.Interventions.AutoRate = float64(rep.Interventions.AutoAuthorized) / float64(total)
	}
	slices.SortFunc(byCat, func(a, b assistantwire.SelfCheckCategoryCount) int {
		return cmp.Or(b.Manual-a.Manual, b.AutoAuthorized-a.AutoAuthorized, strings.Compare(a.Category, b.Category))
	})
	rep.Interventions.ByCategory = byCat
	for _, cat := range byCat {
		if cat.Manual <= 0 {
			continue
		}
		rep.Hotspots.TopManualApprovals = append(rep.Hotspots.TopManualApprovals, cat)
		if len(rep.Hotspots.TopManualApprovals) >= selfCheckTopLimit {
			break
		}
	}
}

func (s *Service) collectSelfCheckPurposes(ctx context.Context, until time.Time, windowHours int) []assistantwire.SelfCheckPurposeFailure {
	byPurpose := map[string]assistantwire.SelfCheckPurposeFailure{}
	liveHealthy := map[string]bool{}

	for _, snap := range s.purposeHealth.snapshots("") {
		if snap.State == assistantwire.PurposeCircuitClosed && snap.WindowCalls >= purposeCircuitMinSamples && snap.WindowFailures == 0 {
			liveHealthy[snap.Purpose] = true
			continue
		}
		if snap.WindowFailures == 0 && snap.TotalFailures == 0 && snap.State == assistantwire.PurposeCircuitClosed {
			continue
		}
		calls := int64(snap.WindowCalls)
		failures := int64(snap.WindowFailures)
		rate := snap.FailureRate
		if calls == 0 && snap.TotalCalls > 0 {
			calls = snap.TotalCalls
			failures = snap.TotalFailures
			rate = float64(failures) / float64(calls)
		}
		cand := assistantwire.SelfCheckPurposeFailure{
			Purpose:        snap.Purpose,
			Provider:       snap.Provider,
			Model:          snap.Model,
			Calls:          calls,
			Failures:       failures,
			FailureRate:    rate,
			CircuitState:   snap.State,
			ActiveFallback: snap.ActiveFallback,
		}
		if prev, ok := byPurpose[snap.Purpose]; !ok || purposeFailureMoreSevere(cand, prev) {
			byPurpose[snap.Purpose] = cand
		}
	}

	if st := s.modelUsageStore(); st != nil {
		days := max(2, (windowHours+23)/24+1)
		usageMap, err := st.ModelUsageByPurpose(ctx, until, days)
		if err != nil {
			s.logf("self_check: model usage: %v", err)
		} else {
			for purpose, u := range usageMap {
				if u.Calls <= 0 || u.Failures <= 0 {
					continue
				}
				// If the current live binding has already proven healthy (>= minSamples with 0 failures),
				// do not resurrect stale pre-switch DB failures from a previously replaced provider.
				if liveHealthy[purpose] {
					continue
				}
				rate := float64(u.Failures) / float64(u.Calls)
				existing, exists := byPurpose[purpose]
				if !exists {
					byPurpose[purpose] = assistantwire.SelfCheckPurposeFailure{
						Purpose:      purpose,
						Calls:        u.Calls,
						Failures:     u.Failures,
						FailureRate:  rate,
						CircuitState: assistantwire.PurposeCircuitClosed,
					}
					continue
				}
				// Preserve live tripped window stats when circuit is open/half-open; when adopting larger cross-provider
				// DB totals on a closed entry, clear Provider/Model so older failures are never misattributed.
				if existing.CircuitState == assistantwire.PurposeCircuitClosed && u.Calls > existing.Calls {
					existing.Provider = ""
					existing.Model = ""
					existing.Calls = u.Calls
					existing.Failures = u.Failures
					existing.FailureRate = rate
					byPurpose[purpose] = existing
				}
			}
		}
	}

	out := make([]assistantwire.SelfCheckPurposeFailure, 0, len(byPurpose))
	for _, item := range byPurpose {
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b assistantwire.SelfCheckPurposeFailure) int {
		if purposeFailureMoreSevere(a, b) {
			return -1
		}
		if purposeFailureMoreSevere(b, a) {
			return 1
		}
		return strings.Compare(a.Purpose, b.Purpose)
	})
	if len(out) > selfCheckTopLimit {
		out = out[:selfCheckTopLimit]
	}
	return out
}

func purposeFailureMoreSevere(a, b assistantwire.SelfCheckPurposeFailure) bool {
	aTripped := a.CircuitState == assistantwire.PurposeCircuitOpen || a.CircuitState == assistantwire.PurposeCircuitHalfOpen
	bTripped := b.CircuitState == assistantwire.PurposeCircuitOpen || b.CircuitState == assistantwire.PurposeCircuitHalfOpen
	if aTripped != bTripped {
		return aTripped
	}
	if a.FailureRate != b.FailureRate {
		return a.FailureRate > b.FailureRate
	}
	if a.Failures != b.Failures {
		return a.Failures > b.Failures
	}
	return a.Purpose < b.Purpose
}

func (s *Service) collectSelfCheckStalled(ctx context.Context, now time.Time) assistantwire.SelfCheckStalledSummary {
	summary := assistantwire.SelfCheckStalledSummary{Samples: []assistantwire.SelfCheckStalledTask{}}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("self_check: load todos: %v", err)
		summary.Unknown = true
		return summary
	}
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.CancelledAt != nil || t.SomedayUntil != nil || t.isConcern() {
			continue
		}
		if t.Supervision == nil {
			continue
		}
		var stalledState assistantwire.StalledTodoState
		switch t.Supervision.State {
		case reviewParked:
			summary.Parked++
			stalledState = assistantwire.StalledStateParked
		case reviewNeedsUser:
			summary.NeedsUser++
			stalledState = assistantwire.StalledStateNeedsUser
		case reviewPending:
			summary.PendingReview++
			continue
		default:
			continue
		}
		refAt := t.Supervision.UpdatedAt
		if refAt.IsZero() {
			refAt = t.UpdatedAt
		}
		if refAt.IsZero() {
			refAt = t.CreatedAt
		}
		ageHours := 0
		if !refAt.IsZero() && now.After(refAt) {
			ageHours = int(now.Sub(refAt) / time.Hour)
		}
		summary.Samples = append(summary.Samples, assistantwire.SelfCheckStalledTask{
			TodoID:   wireids.TodoID(t.ID),
			Title:    textfmt.Clip(textfmt.OneLine(t.Title), 60),
			State:    stalledState,
			AgeHours: ageHours,
		})
	}
	s.todos.mu.RUnlock()

	summary.Total = summary.Parked + summary.NeedsUser
	summary.Unattended = len(s.unattendedHandedOut())
	slices.SortFunc(summary.Samples, func(a, b assistantwire.SelfCheckStalledTask) int {
		return cmp.Or(b.AgeHours-a.AgeHours, strings.Compare(string(a.TodoID), string(b.TodoID)))
	})
	if len(summary.Samples) > selfCheckTopLimit {
		summary.Samples = summary.Samples[:selfCheckTopLimit]
	}
	return summary
}

// verifyBotGroupCandidate performs a fail-closed read-only check via AppInbox to ensure target is an active,
// visibility-permitted group chat (never a 1:1 bot_dm/owner_dm, disabled, or excluded chat) for bot-identity sends.
func (s *Service) verifyBotGroupCandidate(ctx context.Context, channel, target string) bool {
	options := s.prepareOutboundOptions(ctx, channel, target, parsedOutboundMessage{}, "bot")
	for _, opt := range options {
		if opt.Connector == channel &&
			opt.Identity == connectorwire.OutboundIdentityBot &&
			!opt.Disabled &&
			opt.ChatScope == connectorwire.OutboundChatScopeGroup {
			return true
		}
	}
	return false
}

// collectSelfCheckBotCandidates finds strictly verified bot-channel group targets (channel=larkcli, identity=bot,
// let_through.kind=card, outcome=sent|already_delivered, non-recalled, verified active group scope) manually approved
// >= selfCheckBotRepeatMin times in [since, until) without an existing standing authorization.
// Owner-identity (send-as-user) rows and 1:1 DMs are ALWAYS excluded.
func (s *Service) collectSelfCheckBotCandidates(ctx context.Context, since, until time.Time) []botRuleCandidate {
	st, ok := s.store().(selfCheckSentAsUserArchiveStore)
	if !ok {
		return nil
	}
	rows, err := st.SentAsUsersForArchive(ctx, "larkcli", since, until)
	if err != nil {
		s.logf("self_check: sent_as_user: %v", err)
		return nil
	}
	type key struct {
		target   string
		scenario string
	}
	counts := map[key]int{}
	for _, row := range rows {
		if row.At.Before(since) || !row.At.Before(until) || row.RecalledAt != nil ||
			row.Connector != "larkcli" || row.Action != "message_send" {
			continue
		}
		var target struct {
			Chat     string `json:"chat"`
			Identity string `json:"identity"`
		}
		if json.Unmarshal(row.Target, &target) != nil {
			continue
		}
		// Hard safety boundary: NEVER suggest standing authorization for send-as-user (identity != "bot").
		if target.Identity != "bot" || !validMessageChat(target.Chat) {
			continue
		}
		var through struct {
			Kind     string `json:"kind"`
			Scenario string `json:"scenario"`
			Outcome  string `json:"outcome"`
		}
		if json.Unmarshal(row.LetThrough, &through) != nil {
			continue
		}
		if through.Kind != "card" {
			continue
		}
		if through.Outcome != "sent" && through.Outcome != "already_delivered" {
			continue
		}
		if through.Scenario != "assistant_message" && through.Scenario != "inbox_reply" {
			continue
		}
		counts[key{target: target.Chat, scenario: through.Scenario}]++
	}

	var preverified []botRuleCandidate
	for k, n := range counts {
		if n < selfCheckBotRepeatMin {
			continue
		}
		grant, err := s.messageGrant(ctx, "larkcli", k.target, k.scenario, "bot")
		if err != nil || grant != nil {
			continue
		}
		preverified = append(preverified, botRuleCandidate{
			channel:  "larkcli",
			target:   k.target,
			scenario: k.scenario,
			count:    n,
		})
	}
	slices.SortFunc(preverified, func(a, b botRuleCandidate) int {
		return cmp.Or(b.count-a.count, strings.Compare(a.target, b.target), strings.Compare(a.scenario, b.scenario))
	})

	verifiedGroup := map[string]bool{}
	var out []botRuleCandidate
	for _, cand := range preverified {
		allowed, checked := verifiedGroup[cand.target]
		if !checked {
			allowed = s.verifyBotGroupCandidate(ctx, cand.channel, cand.target)
			verifiedGroup[cand.target] = allowed
		}
		if !allowed {
			continue
		}
		out = append(out, cand)
		if len(out) >= selfCheckRecMaxPerBucket {
			break
		}
	}
	return out
}

func buildSelfCheckRecommendations(lang i18n.Lang, rep *assistantwire.SelfCheckReport, botCandidates []botRuleCandidate) []assistantwire.SelfCheckRecommendation {
	var recs []assistantwire.SelfCheckRecommendation

	// 1. Verified bot-channel group standing authorization candidates (never send-as-user or 1:1 DM).
	for _, cand := range botCandidates {
		recs = append(recs, assistantwire.SelfCheckRecommendation{
			Code:     assistantwire.SelfCheckRecStandingAuthBot,
			Target:   cand.target,
			Scenario: cand.scenario,
			Count:    cand.count,
			Message: i18n.T(lang, "assistant-self_check.rec_standing_auth_bot", i18n.Args{
				"channel":  cand.channel,
				"target":   cand.target,
				"scenario": selfCheckScenarioLabel(lang, cand.scenario),
				"count":    cand.count,
				"hours":    rep.WindowHours,
			}),
		})
	}

	// 2. Tripped or high-error-rate (>20% over >= minSamples) background model purposes.
	modelRecs := 0
	for _, fp := range rep.Hotspots.FailingPurposes {
		if modelRecs >= selfCheckRecMaxPerBucket {
			break
		}
		tripped := fp.CircuitState == assistantwire.PurposeCircuitOpen || fp.CircuitState == assistantwire.PurposeCircuitHalfOpen
		highRate := fp.Calls >= purposeCircuitMinSamples && fp.Failures*purposeCircuitFailDen > fp.Calls*purposeCircuitFailNum
		if !tripped && !highRate {
			continue
		}
		rateText := percent(fp.FailureRate)
		var msg string
		if fp.ActiveFallback != "" {
			msg = i18n.T(lang, "assistant-self_check.rec_model_purpose_fallback_active", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls, "rate": rateText, "fallback": fp.ActiveFallback,
			})
		} else {
			msg = i18n.T(lang, "assistant-self_check.rec_model_purpose_high_error", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls, "rate": rateText,
			})
		}
		recs = append(recs, assistantwire.SelfCheckRecommendation{
			Code:    assistantwire.SelfCheckRecModelFallback,
			Target:  fp.Purpose,
			Count:   int(fp.Failures),
			Message: msg,
		})
		modelRecs++
	}

	// 3. Repeated non-decision platform cards (card ledger bugs).
	if !rep.Interventions.CardsUnknown && rep.Interventions.CardBugs >= 2 && rep.Interventions.TopCardBug != "" {
		recs = append(recs, assistantwire.SelfCheckRecommendation{
			Code:   assistantwire.SelfCheckRecCardLedgerBugs,
			Target: rep.Interventions.TopCardBug,
			Count:  rep.Interventions.CardBugs,
			Message: i18n.T(lang, "assistant-self_check.rec_card_ledger_bugs", i18n.Args{
				"count": rep.Interventions.CardBugs, "source": rep.Interventions.TopCardBug, "top_count": rep.Interventions.TopCardBugN,
			}),
		})
	}

	// 4. Stalled task backlog (parked / needs_user).
	if st := rep.Hotspots.StalledTasks; !st.Unknown && (st.Total >= 3 || st.NeedsUser >= 2) {
		recs = append(recs, assistantwire.SelfCheckRecommendation{
			Code:  assistantwire.SelfCheckRecStalledBacklog,
			Count: st.Total,
			Message: i18n.T(lang, "assistant-self_check.rec_stalled_tasks", i18n.Args{
				"total": st.Total, "parked": st.Parked, "needs_user": st.NeedsUser,
			}),
		})
	}

	// 5. Healthy zero-intervention day OR explicit owner-boundary manual confirmation reminder.
	if len(recs) == 0 {
		switch {
		case !rep.Interventions.Unknown && !rep.Interventions.CardsUnknown && !rep.Hotspots.StalledTasks.Unknown &&
			rep.Interventions.Manual == 0 && len(rep.Hotspots.FailingPurposes) == 0 &&
			rep.Hotspots.StalledTasks.Total == 0 && rep.Interventions.CardBugs == 0:
			recs = append(recs, assistantwire.SelfCheckRecommendation{
				Code: assistantwire.SelfCheckRecHealthyDay,
				Message: i18n.T(lang, "assistant-self_check.rec_healthy_day", i18n.Args{
					"hours": rep.WindowHours,
				}),
			})
		case !rep.Interventions.Unknown && rep.Interventions.Manual > 0:
			recs = append(recs, assistantwire.SelfCheckRecommendation{
				Code:  assistantwire.SelfCheckRecKeepManualBoundary,
				Count: rep.Interventions.Manual,
				Message: i18n.T(lang, "assistant-self_check.rec_keep_manual_boundary", i18n.Args{
					"count": rep.Interventions.Manual,
				}),
			})
		}
	}
	return recs
}

func selfCheckCategoryLabel(lang i18n.Lang, c assistantwire.SelfCheckCategoryCount) string {
	if c.Category == string(c.Kind) && c.Kind != "" && c.Kind != assistantwire.SelfCheckApprovalOther {
		return confirmationKind(lang, string(c.Kind))
	}
	return c.Category
}

func selfCheckCircuitLabel(lang i18n.Lang, state assistantwire.PurposeCircuitState) string {
	switch state {
	case assistantwire.PurposeCircuitOpen:
		return i18n.T(lang, "assistant-self_check.circuit_open")
	case assistantwire.PurposeCircuitHalfOpen:
		return i18n.T(lang, "assistant-self_check.circuit_half_open")
	default:
		return i18n.T(lang, "assistant-self_check.circuit_closed")
	}
}

func formatSelfCheckCategories(lang i18n.Lang, categories []assistantwire.SelfCheckCategoryCount) string {
	var parts []string
	for _, c := range categories {
		if c.Manual <= 0 {
			continue
		}
		parts = append(parts, i18n.T(lang, "assistant-self_check.category_item", i18n.Args{
			"category": selfCheckCategoryLabel(lang, c), "count": c.Manual,
		}))
		if len(parts) >= 3 {
			break
		}
	}
	return strings.Join(parts, i18n.T(lang, "assistant-self_check.list_sep"))
}

func renderSelfCheckLines(lang i18n.Lang, rep assistantwire.SelfCheckReport) []string {
	lines := []string{
		i18n.T(lang, "assistant-self_check.heading", i18n.Args{"hours": rep.WindowHours}),
	}

	// Q1: human interventions
	switch {
	case rep.Interventions.Unknown:
		lines = append(lines, i18n.T(lang, "assistant-self_check.q1_unknown"))
	case rep.Interventions.Manual == 0:
		lines = append(lines, i18n.T(lang, "assistant-self_check.q1_summary_none", i18n.Args{
			"auto": rep.Interventions.AutoAuthorized,
		}))
	default:
		cats := formatSelfCheckCategories(lang, rep.Interventions.ByCategory)
		if cats == "" {
			lines = append(lines, i18n.T(lang, "assistant-self_check.q1_summary_plain", i18n.Args{
				"manual": rep.Interventions.Manual, "auto": rep.Interventions.AutoAuthorized,
			}))
		} else {
			lines = append(lines, i18n.T(lang, "assistant-self_check.q1_summary", i18n.Args{
				"manual": rep.Interventions.Manual, "auto": rep.Interventions.AutoAuthorized, "categories": cats,
			}))
		}
	}
	if rep.Interventions.CardsUnknown {
		lines = append(lines, i18n.T(lang, "assistant-self_check.q1_cards_unknown"))
	} else if rep.Interventions.CardsPushed > 0 || rep.Interventions.CardsHeld > 0 || rep.Interventions.CardBugs > 0 {
		lines = append(lines, i18n.T(lang, "assistant-self_check.q1_cards", i18n.Args{
			"pushed": rep.Interventions.CardsPushed, "held": rep.Interventions.CardsHeld, "bugs": rep.Interventions.CardBugs,
		}))
	}

	// Q2: top repeated approvals, failing background models, stalled tasks
	hasHotspot := false
	if len(rep.Hotspots.TopManualApprovals) > 0 {
		top := rep.Hotspots.TopManualApprovals[0]
		lines = append(lines, i18n.T(lang, "assistant-self_check.q2_top_approval", i18n.Args{
			"category": selfCheckCategoryLabel(lang, top), "count": top.Manual,
		}))
		hasHotspot = true
	}
	if len(rep.Hotspots.FailingPurposes) > 0 {
		fp := rep.Hotspots.FailingPurposes[0]
		stateText := selfCheckCircuitLabel(lang, fp.CircuitState)
		if fp.ActiveFallback != "" {
			lines = append(lines, i18n.T(lang, "assistant-self_check.q2_top_purpose_fallback", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls,
				"rate": percent(fp.FailureRate), "state": stateText, "fallback": fp.ActiveFallback,
			}))
		} else {
			lines = append(lines, i18n.T(lang, "assistant-self_check.q2_top_purpose", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls,
				"rate": percent(fp.FailureRate), "state": stateText,
			}))
		}
		hasHotspot = true
	}
	if rep.Hotspots.StalledTasks.Unknown {
		lines = append(lines, i18n.T(lang, "assistant-self_check.q2_stalled_unknown"))
		hasHotspot = true
	} else if st := rep.Hotspots.StalledTasks; st.Total > 0 {
		lines = append(lines, i18n.T(lang, "assistant-self_check.q2_stalled", i18n.Args{
			"total": st.Total, "parked": st.Parked, "needs_user": st.NeedsUser,
		}))
		hasHotspot = true
	}
	if !hasHotspot {
		lines = append(lines, i18n.T(lang, "assistant-self_check.q2_none"))
	}

	if line := selfcheck.RenderEfficiencyLine(lang, rep.Throughput); line != "" {
		lines = append(lines, line)
	}

	// Q3: concrete recommendations
	for _, rec := range rep.Recommendations {
		lines = append(lines, rec.Message)
	}
	return lines
}

// selfCheckReportText returns the daily self-check block appended quietly to the once-a-day card ledger digest
// (reportCardLedger); empty when there are no actionable findings to report.
func (s *Service) selfCheckReportText(ctx context.Context, now time.Time) string {
	rep := s.selfCheckAtOpts(ctx, now, s.location(ctx), s.lang(ctx), selfCheckDefaultHours, false)
	if !rep.Actionable() {
		return ""
	}
	return strings.Join(rep.Lines, "\n")
}

// selfCheckBriefLines returns concise highlight lines for the daily briefing's confirmation section only when
// notable operational issues exist (tripped/failing background model, stalled tasks, or a bot standing-rule candidate).
func (s *Service) selfCheckBriefLines(ctx context.Context, lang i18n.Lang, now time.Time, loc *time.Location) []string {
	if loc == nil {
		loc = s.location(ctx)
	}
	rep := s.selfCheckAtOpts(ctx, now, loc, lang, selfCheckDefaultHours, false)
	var out []string
	for _, fp := range rep.Hotspots.FailingPurposes {
		tripped := fp.CircuitState == assistantwire.PurposeCircuitOpen || fp.CircuitState == assistantwire.PurposeCircuitHalfOpen
		highRate := fp.Calls >= purposeCircuitMinSamples && fp.Failures*purposeCircuitFailDen > fp.Calls*purposeCircuitFailNum
		if !tripped && !highRate {
			continue
		}
		if fp.ActiveFallback != "" {
			out = append(out, i18n.T(lang, "assistant-self_check.brief_purpose_fallback", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls,
				"rate": percent(fp.FailureRate), "fallback": fp.ActiveFallback,
			}))
		} else {
			out = append(out, i18n.T(lang, "assistant-self_check.brief_purpose_tripped", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls,
				"rate": percent(fp.FailureRate), "state": selfCheckCircuitLabel(lang, fp.CircuitState),
			}))
		}
		break
	}
	if st := rep.Hotspots.StalledTasks; !st.Unknown && st.Total > 0 {
		out = append(out, i18n.T(lang, "assistant-self_check.brief_stalled", i18n.Args{
			"total": st.Total, "parked": st.Parked, "needs_user": st.NeedsUser,
		}))
	}
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecStandingAuthBot {
			out = append(out, i18n.T(lang, "assistant-self_check.brief_bot_rule", i18n.Args{
				"channel":  "larkcli",
				"target":   rec.Target,
				"scenario": selfCheckScenarioLabel(lang, rec.Scenario),
				"count":    rec.Count,
				"hours":    rep.WindowHours,
			}))
			break
		}
	}
	return out
}

// selfCheckRoutes registers GET /api/v1/assistant/self-check (full credentials only).
func (s *Service) selfCheckRoutes() {
	s.handle("GET /api/v1/assistant/self-check", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		hours := selfCheckDefaultHours
		if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > selfCheckMaxHours {
				apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-north_star.bad_query"))
				return
			}
			hours = n
		}
		lang := s.requestCtxLang(r.Context())
		if rawLang := strings.TrimSpace(r.URL.Query().Get("lang")); rawLang != "" {
			if resolved := i18n.Match(rawLang); resolved != "" {
				lang = resolved
			}
		}
		rep := s.selfCheckAt(r.Context(), time.Now(), s.location(r.Context()), lang, hours)
		apierr.WriteJSON(w, rep)
	})
}

func selfCheckSettings(ctx context.Context, s *Service) Settings {
	if s.hub != nil {
		return s.settings(ctx)
	}
	v, _ := s.settingsLastGood(ctx)
	return v
}

// Read-only, fail-open 24h & 7d throughput metrics attached to GET /api/v1/assistant/self-check.
//
// Aggregates four observational signals from existing tables without adding storage or affecting
// SelfCheckReport.Actionable():
//   1. Token & turn throughput (machine_usage via db.UsageSpans; turns are model requests), split
//      deterministically by machine and engine.
//   2. Daytime vs nighttime turn and token share in the owner's timezone, aligned with configured
//      todos_v2_quiet_hours (falling back to 23:00-08:59 local when unset or invalid).
//   3. Concurrent active worker watermark (O(N log N) sweep-line over bounded session_work_events intervals +
//      5-minute worker state samples + decorated reachable live active workers when available).
//   4. Human interventions per 1,000 turns (NorthStarCards / ConfirmationCounts over total turns, safe 0 on zero turns).

const (
	selfCheckThroughputTopLimit = 16
	selfCheckThroughputDays     = 7
	selfCheckThroughputTimeout  = 8 * time.Second
	selfCheckWorkerOpenCap      = 2 * time.Hour
	selfCheckDefaultNightWindow = "23:00-08:59"
	selfCheckMethodFsStat       = "fs.stat"
	selfCheckMethodFileRead     = "file.read"
)

var selfCheckDefaultQuietWindow = todosV2QuietWindow{
	startMin: 23 * 60, // 23:00 inclusive
	endMin:   9 * 60,  // 09:00 exclusive (covers 23:00-08:59)
}

var selfCheckWorkerEventKinds = []string{
	"sample",
	"resumed",
	"continued",
	"limit_continued",
	"woke",
	"triaged",
	"failed",
	"withdrawn",
}

type selfCheckUsageSpanStore interface {
	UsageSpans(ctx context.Context, bounds []time.Time, by db.UsageBy) ([]db.UsageSpan, error)
}

type selfCheckWorkEventStore interface {
	WorkEventsBetween(ctx context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error)
}

type workerInterval struct {
	start time.Time
	end   time.Time
}

// collectSelfCheckThroughput gathers observational 24h and 7d throughput metrics anchored at until in loc.
// Strictly read-only, bounded by selfCheckThroughputTimeout, and fail-open: returns nil when ctx is canceled
// or no underlying database sub-source is available or succeeds (even when live Devices is configured).
func (s *Service) collectSelfCheckThroughput(
	ctx context.Context,
	until time.Time,
	loc *time.Location,
	prefetched7dCards []db.NorthStarCard,
	hasPrefetched7dCards bool,
) *assistantwire.SelfCheckThroughput {
	if ctx.Err() != nil {
		return nil
	}
	tctx, cancel := context.WithTimeout(ctx, selfCheckThroughputTimeout)
	defer cancel()

	if loc == nil {
		loc = time.UTC
	}
	// Truncate to Postgres timestamptz microsecond resolution so span boundaries and inclusive -1µs clamps
	// never collapse to duplicate timestamps when now has sub-microsecond nanoseconds.
	until = until.UTC().Truncate(time.Microsecond)
	win24hStart := until.Add(-24 * time.Hour)
	win7dStart := until.Add(-selfCheckThroughputDays * 24 * time.Hour)

	nightWindowLabel, nightWin := resolveSelfCheckNightWindow(selfCheckSettings(tctx, s))
	out := &assistantwire.SelfCheckThroughput{
		Timezone:    loc.String(),
		NightWindow: nightWindowLabel,
		ByMachine:   []assistantwire.SelfCheckMachineThroughput{},
		ByEngine:    []assistantwire.SelfCheckEngineThroughput{},
	}

	usageHasData, usageComplete := s.collectSelfCheckUsageThroughput(tctx, out, win7dStart, win24hStart, until, loc, nightWin)
	workersHistoryOK := s.collectSelfCheckWorkerConcurrency(tctx, out, win7dStart, win24hStart, until)
	interventionsOK := s.collectSelfCheckThroughputInterventions(tctx, out, win7dStart, win24hStart, until, prefetched7dCards, hasPrefetched7dCards)
	eff := collectSelfCheckEfficiency(tctx, s, win7dStart, win24hStart, until, out.TotalTokens7d, !usageComplete)
	effHasSignal := selfcheck.HasEfficiencySignal(eff)

	if !usageHasData && !workersHistoryOK && !interventionsOK && !effHasSignal {
		return nil
	}
	out.UsageUnknown = !usageComplete
	out.WorkersUnknown = !workersHistoryOK
	out.InterventionsUnknown = !interventionsOK
	out.Efficiency = eff

	if usageHasData && interventionsOK {
		out.InterventionsPer1kTurns24h = selfcheck.FiniteRatePer1k(out.HumanInterventions24h, out.TotalTurns24h)
		out.InterventionsPer1kTurns7d = selfcheck.FiniteRatePer1k(out.HumanInterventions7d, out.TotalTurns7d)
	}
	return out
}

// collectSelfCheckUsageThroughput queries machine_usage spans aligned to local clock hours so one bounded
// 7d read yields exact 24h/7d totals, per-machine/per-engine splits, and daytime/nighttime shares.
// Returns (hasData, complete): if UsageByMachine succeeds but UsageByAgent fails or ctx cancels, hasData is
// true (retaining totals and machine splits) while complete is false so UsageUnknown is set honestly.
func (s *Service) collectSelfCheckUsageThroughput(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
	loc *time.Location,
	nightWin todosV2QuietWindow,
) (hasData, complete bool) {
	if ctx.Err() != nil {
		return false, false
	}
	uStore, ok := s.store().(selfCheckUsageSpanStore)
	if !ok {
		return false, false
	}
	bounds := buildThroughputUsageBoundsForWindow(win7dStart, win24hStart, until, loc, nightWin)
	if len(bounds) < 2 {
		return false, false
	}
	spanCount := len(bounds) - 1

	machineSpans, err := uStore.UsageSpans(ctx, bounds, db.UsageByMachine)
	if err != nil {
		s.logf("self_check: throughput usage by machine: %v", err)
		return false, false
	}
	if ctx.Err() != nil {
		return false, false
	}

	byMachine := map[string]*assistantwire.SelfCheckMachineThroughput{}
	for _, sp := range machineSpans {
		if sp.Span < 0 || sp.Span >= spanCount {
			continue
		}
		tok := spanTotalTokens(sp)
		turns := max(int64(sp.Requests), 0)
		if tok == 0 && turns == 0 {
			continue
		}
		spanStart := bounds[sp.Span]
		in24h := !spanStart.Before(win24hStart)
		day := !nightWin.contains(spanStart.In(loc))

		out.TotalTokens7d += tok
		out.TotalTurns7d += turns
		if day {
			out.DayNight7d.DayTokens += tok
			out.DayNight7d.DayTurns += turns
		} else {
			out.DayNight7d.NightTokens += tok
			out.DayNight7d.NightTurns += turns
		}
		if in24h {
			out.TotalTokens24h += tok
			out.TotalTurns24h += turns
			if day {
				out.DayNight24h.DayTokens += tok
				out.DayNight24h.DayTurns += turns
			} else {
				out.DayNight24h.NightTokens += tok
				out.DayNight24h.NightTurns += turns
			}
		}

		machineKey := selfcheck.NormalizeMachineID(sp.Machine)
		entry := byMachine[machineKey]
		if entry == nil {
			machineName := ""
			if machineKey != "" && machineKey != "unknown" {
				if m, ok := s.fleetMachine(machineKey); ok {
					machineName = strings.TrimSpace(m.Name)
				}
			}
			entry = &assistantwire.SelfCheckMachineThroughput{
				MachineID:   wireids.MachineID(machineKey),
				MachineName: machineName,
			}
			byMachine[machineKey] = entry
		}
		entry.Tokens7d += tok
		entry.Turns7d += turns
		if in24h {
			entry.Tokens24h += tok
			entry.Turns24h += turns
		}
	}

	out.AvgDailyTokens7d = out.TotalTokens7d / selfCheckThroughputDays
	selfcheck.FinalizeDayNightSplit(&out.DayNight24h)
	selfcheck.FinalizeDayNightSplit(&out.DayNight7d)

	machines := make([]assistantwire.SelfCheckMachineThroughput, 0, len(byMachine))
	for _, entry := range byMachine {
		machines = append(machines, *entry)
	}
	slices.SortFunc(machines, func(a, b assistantwire.SelfCheckMachineThroughput) int {
		return cmp.Or(
			cmp.Compare(b.Tokens7d, a.Tokens7d),
			cmp.Compare(b.Tokens24h, a.Tokens24h),
			strings.Compare(string(a.MachineID), string(b.MachineID)),
		)
	})
	if len(machines) > selfCheckThroughputTopLimit {
		machines = machines[:selfCheckThroughputTopLimit]
	}
	out.ByMachine = machines

	if ctx.Err() != nil {
		return true, false
	}
	agentSpans, err := uStore.UsageSpans(ctx, bounds, db.UsageByAgent)
	if err != nil {
		s.logf("self_check: throughput usage by engine: %v", err)
		return true, false
	}
	if ctx.Err() != nil {
		return true, false
	}
	byEngine := map[string]*assistantwire.SelfCheckEngineThroughput{}
	for _, sp := range agentSpans {
		if sp.Span < 0 || sp.Span >= spanCount {
			continue
		}
		tok := spanTotalTokens(sp)
		turns := max(int64(sp.Requests), 0)
		if tok == 0 && turns == 0 {
			continue
		}
		in24h := !bounds[sp.Span].Before(win24hStart)
		engine := selfcheck.NormalizeEngine(sp.Agent)
		entry := byEngine[engine]
		if entry == nil {
			entry = &assistantwire.SelfCheckEngineThroughput{Engine: engine}
			byEngine[engine] = entry
		}
		entry.Tokens7d += tok
		entry.Turns7d += turns
		if in24h {
			entry.Tokens24h += tok
			entry.Turns24h += turns
		}
	}
	engines := make([]assistantwire.SelfCheckEngineThroughput, 0, len(byEngine))
	for _, entry := range byEngine {
		engines = append(engines, *entry)
	}
	slices.SortFunc(engines, func(a, b assistantwire.SelfCheckEngineThroughput) int {
		return cmp.Or(
			cmp.Compare(b.Tokens7d, a.Tokens7d),
			cmp.Compare(b.Tokens24h, a.Tokens24h),
			strings.Compare(a.Engine, b.Engine),
		)
	})
	if len(engines) > selfCheckThroughputTopLimit {
		engines = engines[:selfCheckThroughputTopLimit]
	}
	out.ByEngine = engines
	return true, true
}

// collectSelfCheckWorkerConcurrency computes 24h & 7d peak concurrent active workers from session_work_events
// and reads the live instantaneous active worker count from reachable fleet machines. Returns true ONLY when
// historical work-events could be read (decoupled from live Devices presence so DB errors are never masked).
func (s *Service) collectSelfCheckWorkerConcurrency(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
) bool {
	if ctx.Err() != nil {
		return false
	}
	if currentActive, liveOK := s.currentActiveWorkers(ctx); liveOK {
		out.CurrentActiveWorkers = currentActive
	}

	evStore, ok := s.store().(selfCheckWorkEventStore)
	if !ok {
		return false
	}
	queryStart := win7dStart.Add(-selfCheckWorkerOpenCap)
	inclusiveUntil := selfcheck.InclusiveUntil(queryStart, until)
	events, err := evStore.WorkEventsBetween(ctx, queryStart, inclusiveUntil, selfCheckWorkerEventKinds)
	if err != nil {
		s.logf("self_check: throughput work events: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}

	intervals := buildWorkerIntervals(events, until)
	sweepPeak24h := peakConcurrentIntervals(intervals, win24hStart, until)
	sweepPeak7d := peakConcurrentIntervals(intervals, win7dStart, until)

	var samplePeak24h, samplePeak7d int
	for _, e := range events {
		if e.Kind != "sample" || e.At.Before(win7dStart) || !e.At.Before(until) {
			continue
		}
		w := selfcheck.WorkEventInt(e.Detail, proto.StateWorking)
		if w > samplePeak7d {
			samplePeak7d = w
		}
		if !e.At.Before(win24hStart) && w > samplePeak24h {
			samplePeak24h = w
		}
	}

	out.PeakConcurrentWorkers24h = max(sweepPeak24h, samplePeak24h, out.CurrentActiveWorkers)
	out.PeakConcurrentWorkers7d = max(sweepPeak7d, samplePeak7d, out.PeakConcurrentWorkers24h)
	return true
}

func (s *Service) collectSelfCheckThroughputInterventions(
	ctx context.Context,
	out *assistantwire.SelfCheckThroughput,
	win7dStart, win24hStart, until time.Time,
	prefetched7dCards []db.NorthStarCard,
	hasPrefetched7dCards bool,
) bool {
	if ctx.Err() != nil {
		return false
	}
	countCards := func(cards []db.NorthStarCard) {
		for _, c := range cards {
			if probeDir(c.Cwd) || c.UserNotifiedAt == nil {
				continue
			}
			at := *c.UserNotifiedAt
			if at.Before(win7dStart) || !at.Before(until) {
				continue
			}
			out.HumanInterventions7d++
			if !at.Before(win24hStart) {
				out.HumanInterventions24h++
			}
		}
	}
	if hasPrefetched7dCards {
		countCards(prefetched7dCards)
		return true
	}

	st := s.store()
	inclusiveUntil := selfcheck.InclusiveUntil(win7dStart, until)

	if nsStore, ok := st.(northStarStore); ok {
		cards, err := nsStore.NorthStarCards(ctx, win7dStart, inclusiveUntil)
		if err != nil {
			s.logf("self_check: throughput north star cards: %v", err)
		} else if ctx.Err() == nil {
			countCards(cards)
			return true
		}
	}

	if ctx.Err() != nil {
		return false
	}
	confStore, ok := st.(confirmationStore)
	if !ok {
		return false
	}
	inclusiveUntil24h := selfcheck.InclusiveUntil(win24hStart, until)
	rows24h, err := confStore.ConfirmationCounts(ctx, win24hStart, inclusiveUntil24h)
	if err != nil {
		s.logf("self_check: throughput confirmation counts 24h: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	rows7d, err := confStore.ConfirmationCounts(ctx, win7dStart, inclusiveUntil)
	if err != nil {
		s.logf("self_check: throughput confirmation counts 7d: %v", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	for _, r := range rows24h {
		out.HumanInterventions24h += max(r.UserNotified, 0)
	}
	for _, r := range rows7d {
		out.HumanInterventions7d += max(r.UserNotified, 0)
	}
	if out.HumanInterventions7d < out.HumanInterventions24h {
		out.HumanInterventions7d = out.HumanInterventions24h
	}
	return true
}

// currentActiveWorkers counts currently working non-assistant, non-hidden, non-archived agent sessions across
// reachable fleet machines using decorated s.listedSessions (aligning with sampleWork and machines_list.go).
func (s *Service) currentActiveWorkers(ctx context.Context) (count int, known bool) {
	if s.devs == nil || ctx.Err() != nil {
		return 0, false
	}
	seen := map[[2]string]bool{}
	for _, d := range s.devs.List() {
		if ctx.Err() != nil {
			break
		}
		if !d.Reachable {
			continue
		}
		if shown, ok := s.devs.Shown(d.ID); ok && !shown.Listed {
			continue
		}
		list, err := s.listedSessions(ctx, d.ID)
		if err != nil {
			s.logf("self_check: throughput listed sessions %s: %v", d.ID, err)
			continue
		}
		for _, c := range list {
			if c.HiddenByDirectory() || c.Assistant || c.Archived || c.State != proto.StateWorking {
				continue
			}
			k := [2]string{d.ID, c.SessionID}
			if !seen[k] {
				seen[k] = true
				count++
			}
		}
	}
	return count, true
}

// buildWorkerIntervals pairs per-session start and end work events into bounded, per-session non-overlapping
// intervals up to until. Every interval — both explicitly closed and unclosed — is capped at
// selfCheckWorkerOpenCap so a missed turn-end event (triage disabled, settle-window restart, or delayed
// withdrawn) can never fabricate multi-day synthetic concurrency spikes across the 7d or 24h windows.
func buildWorkerIntervals(events []db.WorkEvent, until time.Time) []workerInterval {
	if len(events) == 0 {
		return nil
	}
	ordered := events
	if !slices.IsSortedFunc(events, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) }) {
		ordered = slices.Clone(events)
		slices.SortStableFunc(ordered, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) })
	}

	open := map[[2]string]time.Time{}
	intervals := make([]workerInterval, 0, len(ordered)/2+1)
	emitBounded := func(start, end time.Time) {
		if capEnd := start.Add(selfCheckWorkerOpenCap); capEnd.Before(end) {
			end = capEnd
		}
		if end.After(until) {
			end = until
		}
		if start.Before(end) {
			intervals = append(intervals, workerInterval{start: start, end: end})
		}
	}

	for _, e := range ordered {
		if e.SessionID == "" {
			continue
		}
		key := [2]string{e.MachineID, e.SessionID}
		switch e.Kind {
		case "resumed", "continued", "limit_continued", "woke":
			if !e.At.Before(until) {
				continue
			}
			if prev, isOpen := open[key]; isOpen {
				if e.At.Sub(prev) > selfCheckWorkerOpenCap {
					emitBounded(prev, prev.Add(selfCheckWorkerOpenCap))
					open[key] = e.At
				}
			} else {
				open[key] = e.At
			}
		case "triaged", "failed":
			if prev, isOpen := open[key]; isOpen {
				emitBounded(prev, e.At)
				delete(open, key)
			}
		case "withdrawn":
			if by, _ := e.Detail["by"].(string); by == "gone" {
				if prev, isOpen := open[key]; isOpen {
					emitBounded(prev, e.At)
					delete(open, key)
				}
			}
		}
	}

	for _, start := range open {
		if !start.Before(until) {
			continue
		}
		emitBounded(start, until)
	}
	return intervals
}

// peakConcurrentIntervals delegates sweep-line concurrency calculation to assistant/selfcheck.
func peakConcurrentIntervals(intervals []workerInterval, winStart, winEnd time.Time) int {
	converted := make([]selfcheck.WorkerInterval, len(intervals))
	for i, iv := range intervals {
		converted[i] = selfcheck.NewWorkerInterval(iv.start, iv.end)
	}
	return selfcheck.PeakConcurrentIntervals(converted, winStart, winEnd)
}

// resolveSelfCheckNightWindow resolves the local night-window specification for day/night throughput
// classification from assistant.todos_v2_quiet_hours, falling back to 23:00-08:59 ([23:00, 09:00)) when unset or invalid.
func resolveSelfCheckNightWindow(cfg Settings) (string, todosV2QuietWindow) {
	if qh := cfg.todosV2QuietHours(); qh != "" {
		if win, ok := parseTodosV2QuietHours(qh); ok {
			return qh, win
		}
	}
	return selfCheckDefaultNightWindow, selfCheckDefaultQuietWindow
}

func buildThroughputUsageBoundsForWindow(win7dStart, win24hStart, until time.Time, loc *time.Location, nightWin todosV2QuietWindow) []time.Time {
	return selfcheck.BuildThroughputUsageBounds(win7dStart, win24hStart, until, loc, nightWin.startMin, nightWin.endMin)
}

func spanTotalTokens(sp db.UsageSpan) int64 {
	return max(sp.Input, 0) + max(sp.CacheWrite, 0) + max(sp.CacheRead, 0) + max(sp.Output, 0)
}

func isProbeTodo(t *Todo) bool {
	hasCwd := false
	for _, a := range t.Agents {
		if cwd := strings.TrimSpace(a.Cwd); cwd != "" {
			hasCwd = true
			if !probeDir(cwd) {
				return false
			}
		}
	}
	return hasCwd
}

func collectSelfCheckEfficiency(
	ctx context.Context,
	s *Service,
	win7dStart, win24hStart, until time.Time,
	totalTokens7d int64,
	usageUnknown bool,
) *assistantwire.SelfCheckEfficiency {
	if ctx.Err() != nil {
		return nil
	}
	if _, err := s.loadTodoInventory(ctx); err != nil {
		s.logf("self_check: throughput efficiency load todos: %v", err)
		return &assistantwire.SelfCheckEfficiency{Unknown: true, AutoReviewUnknown: true}
	}
	type indexedSample struct {
		todoID string
		sample selfcheck.TodoSample
	}
	s.todos.mu.RLock()
	entries := make([]indexedSample, 0, len(s.todos.todos))
	var completedIDs []string
	for _, t := range s.todos.todos {
		if t == nil || t.isConcern() {
			continue
		}
		probe := isProbeTodo(t)
		sample := selfcheck.NewTodoSample(probe)
		if t.DoneAt != nil && !t.DoneAt.IsZero() && !t.Cancelled() && t.DoneBy != db.DoneByCancelled && t.StartError == "" {
			sample = sample.WithCompleted(*t.DoneAt)
			if !probe && !t.DoneAt.Before(win7dStart) && t.DoneAt.Before(until) {
				if t.ID != "" {
					completedIDs = append(completedIDs, t.ID)
				}
				urls := make([]string, 0, 2+len(t.PRs)+len(t.OtherPRs))
				urls = append(urls, t.PRURL)
				urls = append(urls, t.PRs...)
				if t.PRStatus != nil {
					urls = append(urls, t.PRStatus.URL)
				}
				for _, p := range t.OtherPRs {
					urls = append(urls, p.URL)
				}
				texts := []string{t.Notes, t.DoneReason}
				if t.Check != nil {
					texts = append(texts, t.Check.Reason)
				}
				if t.Supervision != nil && t.Supervision.Progress != nil {
					p := t.Supervision.Progress
					texts = append(texts, p.Text, p.Detail)
				}
				sample = sample.WithURLs(urls...).WithTexts(texts...)
			}
		}
		if t.Supervision != nil && t.Supervision.AutoReview != nil {
			ar := t.Supervision.AutoReview
			at := ar.StartedAt
			if ar.EndedAt != nil && !ar.EndedAt.IsZero() {
				at = *ar.EndedAt
			}
			sample = sample.WithAutoReview(
				at,
				probeDir(ar.Cwd),
				assistantwire.AutoReviewRunState(ar.State),
				"",
				ar.Blocking,
			)
		}
		entries = append(entries, indexedSample{todoID: t.ID, sample: sample})
	}
	s.todos.mu.RUnlock()

	if len(completedIDs) > 0 {
		if batchStore, ok := s.store().(todoRepositoryBatchStore); ok {
			if byTodo, err := batchStore.ListTodoRepositories(ctx, completedIDs); err == nil {
				for i := range entries {
					for _, repo := range byTodo[entries[i].todoID] {
						for _, link := range repo.Links {
							if link.Role == repositorywire.LinkRoleReference {
								continue
							}
							if link.Kind == "pull_request" {
								entries[i].sample = entries[i].sample.WithKnownPR(true)
							} else if link.CanonicalURL != "" {
								entries[i].sample = entries[i].sample.WithURLs(link.CanonicalURL)
							}
						}
					}
				}
			}
		}
	}
	samples := make([]selfcheck.TodoSample, len(entries))
	for i := range entries {
		samples[i] = entries[i].sample
	}
	return selfcheck.ComputeEfficiency(samples, win7dStart, win24hStart, until, totalTokens7d, usageUnknown)
}

func collectSelfCheckInstructionBloat(ctx context.Context, s *Service) *assistantwire.SelfCheckInstructionBloat {
	if ctx.Err() != nil {
		return nil
	}
	cfg := selfCheckSettings(ctx, s)
	var assistantNotes string
	if cfg.Notes != nil {
		assistantNotes = strings.TrimSpace(*cfg.Notes)
	} else if s.hub != nil {
		assistantNotes = s.notes(ctx)
	}
	var dirInputs []selfcheck.DirectionNoteInput
	var rawRepos []selfcheck.RepoTarget
	directionsUnknown := false
	for _, id := range cfg.Leaders {
		if id == "" || id == cfg.Main || id == cfg.BackgroundSupervisor {
			continue
		}
		direction, exists, loaded := s.directionSnapshot(ctx, id)
		if !loaded {
			directionsUnknown = true
		} else if exists && direction.EndedAt == nil && direction.Notes != "" {
			dirInputs = append(dirInputs, selfcheck.NewDirectionNoteInput(id, direction.Name, direction.Notes))
		}
	}
	records, err := s.projectStore().ListProjects(ctx)
	if err != nil {
		directionsUnknown = true
	} else {
		for _, project := range records {
			if projects.RetiredProject(project) {
				continue
			}
			for _, folder := range project.Signals.Folders {
				root := folder.Pattern
				clean := strings.ReplaceAll(root, `\`, "/")
				if len(clean) > 2 && clean[1] == ':' && (clean[0] >= 'A' && clean[0] <= 'Z' || clean[0] >= 'a' && clean[0] <= 'z') {
					clean = clean[2:]
				}
				if folder.MachineID == "" || !path.IsAbs(clean) || strings.ContainsAny(root, "*?[]") ||
					strings.TrimSpace(root) != root || path.Clean(clean) != clean || strings.HasPrefix(root, `\`) {
					continue
				}
				rawRepos = append(rawRepos, selfcheck.NewRepoTarget(string(folder.MachineID), root))
			}
		}
	}
	repos := selfcheck.DedupeRepoTargets(rawRepos, s.canonical, selfcheck.BloatMaxRepos)
	knownReachable := map[string]bool{}
	if s.devs != nil {
		for _, device := range s.devs.List() {
			if device.ID != "" {
				knownReachable[s.canonical(device.ID)] = device.Reachable
			}
		}
	}

	probe := func(pctx context.Context, machine, repoRoot string) ([]selfcheck.RepoFileMeasure, int) {
		if machine == "" || !knownReachable[s.canonical(machine)] || !s.devs.Has(machine) {
			return nil, 1
		}
		paths := make([]string, len(selfcheck.InstructionFileNames))
		for i, name := range selfcheck.InstructionFileNames {
			paths[i] = selfcheck.JoinRepoPath(repoRoot, name)
		}
		var statRes struct {
			Stats []struct {
				Path string `json:"path"`
				Kind string `json:"kind"`
				Size int64  `json:"size"`
			} `json:"stats"`
		}
		if err := s.nodeCall(pctx, machine, selfCheckMethodFsStat, map[string]any{"paths": paths}, &statRes); err != nil {
			return nil, 1
		}
		byPath := make(map[string]struct {
			kind string
			size int64
		}, len(statRes.Stats))
		for _, st := range statRes.Stats {
			byPath[st.Path] = struct {
				kind string
				size int64
			}{kind: st.Kind, size: st.Size}
		}
		var measures []selfcheck.RepoFileMeasure
		skipped := 0
		for i, name := range selfcheck.InstructionFileNames {
			st, ok := byPath[paths[i]]
			if !ok {
				skipped++
				continue
			}
			switch st.kind {
			case "missing":
				continue
			case "denied":
				skipped++
			case "file":
				if st.size <= 0 {
					measures = append(measures, selfcheck.NewRepoFileMeasure(name, 0, 0))
					continue
				}
				if st.size > selfcheck.BloatMaxReadBytes || pctx.Err() != nil {
					measures = append(measures, selfcheck.NewRepoFileMeasure(name, st.size, 0))
					continue
				}
				var fc struct {
					Size      int64  `json:"size"`
					Text      string `json:"text"`
					Truncated bool   `json:"truncated"`
				}
				if err := s.nodeCall(pctx, machine, selfCheckMethodFileRead, map[string]any{"path": paths[i], "offset": 0, "stream": false}, &fc); err != nil {
					measures = append(measures, selfcheck.NewRepoFileMeasure(name, st.size, 0))
					continue
				}
				size := st.size
				if size <= 0 {
					size = max(fc.Size, int64(len(fc.Text)))
				}
				lines := 0
				if !fc.Truncated {
					_, lines = selfcheck.MeasureText(fc.Text)
				}
				measures = append(measures, selfcheck.NewRepoFileMeasure(name, size, lines))
			}
		}
		return measures, skipped
	}

	return selfcheck.AuditInstructionBloat(ctx, assistantNotes, dirInputs, repos, directionsUnknown, probe)
}
