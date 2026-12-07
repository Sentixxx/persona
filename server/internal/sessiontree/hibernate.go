package sessiontree

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultStartupNoOutputMinutes reclaims started children that never produced output.
	DefaultStartupNoOutputMinutes = 30
	// DefaultIdleHibernateMinutes reclaims children idle longer than this threshold.
	DefaultIdleHibernateMinutes = 120
	// DefaultLRUHibernateIdleMinutes is the idle floor when enforcing the per-machine live child cap.
	DefaultLRUHibernateIdleMinutes = 15
	// DefaultMaxLiveChildrenPerMachine is the separate per-machine live child cap.
	DefaultMaxLiveChildrenPerMachine = 6
	// DefaultMaxReclaimPerPass limits how many children a single background pass reclaims per machine.
	DefaultMaxReclaimPerPass = 2
	// DefaultMaxRetries bounds retryable turn error attempts before transitioning to error.
	DefaultMaxRetries = 2
	// DefaultHandoverContextPct is the context usage percentage that triggers parent handover when idle.
	DefaultHandoverContextPct = 60
	// DefaultHandoverBudgetBytes is the hard UTF-8 byte ceiling for a handover startup snapshot (10 KB).
	DefaultHandoverBudgetBytes = 10 * 1024
)

// DefaultRuntimeConfig returns the default session-tree runtime thresholds.
func DefaultRuntimeConfig() proto.SessionTreeRuntimeConfig {
	return proto.SessionTreeRuntimeConfig{
		StartupNoOutputMinutes:    DefaultStartupNoOutputMinutes,
		IdleHibernateMinutes:      DefaultIdleHibernateMinutes,
		LRUHibernateIdleMinutes:   DefaultLRUHibernateIdleMinutes,
		MaxLiveChildrenPerMachine: DefaultMaxLiveChildrenPerMachine,
		MaxReclaimPerPass:         DefaultMaxReclaimPerPass,
		MaxRetries:                DefaultMaxRetries,
		RetryBackoffSeconds:       []int{15, 45},
		HandoverContextPct:        DefaultHandoverContextPct,
		HandoverBudgetBytes:       DefaultHandoverBudgetBytes,
	}
}

// NormalizeRuntimeConfig fills unset or out-of-range fields with safe defaults.
func NormalizeRuntimeConfig(in proto.SessionTreeRuntimeConfig) proto.SessionTreeRuntimeConfig {
	out := DefaultRuntimeConfig()
	if in.StartupNoOutputMinutes > 0 {
		out.StartupNoOutputMinutes = clampInt(in.StartupNoOutputMinutes, 1, 24*60)
	}
	if in.IdleHibernateMinutes > 0 {
		out.IdleHibernateMinutes = clampInt(in.IdleHibernateMinutes, 1, 7*24*60)
	}
	if in.LRUHibernateIdleMinutes > 0 {
		out.LRUHibernateIdleMinutes = clampInt(in.LRUHibernateIdleMinutes, 1, 24*60)
	}
	if in.MaxLiveChildrenPerMachine > 0 {
		out.MaxLiveChildrenPerMachine = clampInt(in.MaxLiveChildrenPerMachine, 1, 64)
	}
	if in.MaxReclaimPerPass > 0 {
		out.MaxReclaimPerPass = clampInt(in.MaxReclaimPerPass, 1, 16)
	}
	if in.MaxRetries > 0 {
		out.MaxRetries = clampInt(in.MaxRetries, 1, 5)
	}
	if len(in.RetryBackoffSeconds) > 0 {
		cleaned := make([]int, 0, len(in.RetryBackoffSeconds))
		for _, sec := range in.RetryBackoffSeconds {
			if sec > 0 {
				cleaned = append(cleaned, clampInt(sec, 1, 3600))
			}
		}
		if len(cleaned) > 0 {
			out.RetryBackoffSeconds = cleaned
		}
	}
	if in.HandoverContextPct > 0 {
		out.HandoverContextPct = clampInt(in.HandoverContextPct, 10, 95)
	}
	if in.HandoverBudgetBytes > 0 {
		out.HandoverBudgetBytes = clampInt(in.HandoverBudgetBytes, 1024, 64*1024)
	}
	return out
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// CheckMachineLiveCap enforces the separate per-machine live child cap (independent of tree logical active budget).
func CheckMachineLiveCap(machine string, liveChildrenOnMachine int, cfg proto.SessionTreeRuntimeConfig) error {
	norm := NormalizeRuntimeConfig(cfg)
	if norm.MaxLiveChildrenPerMachine > 0 && liveChildrenOnMachine >= norm.MaxLiveChildrenPerMachine {
		return fmt.Errorf("%w: machine %s has %d live child processes (limit %d)",
			ErrMachineLiveCapExceeded, strings.TrimSpace(machine), liveChildrenOnMachine, norm.MaxLiveChildrenPerMachine)
	}
	return nil
}

// SelectHibernateCandidates evaluates one machine's tree nodes and picks at most cfg.MaxReclaimPerPass
// children to hibernate in strict priority order:
//   - Priority 1 (startup_no_output): started children that never produced output for >= StartupNoOutputMinutes (default 30 min)
//   - Priority 2 (idle_timeout): idle children inactive for > IdleHibernateMinutes (default 120 min)
//   - Priority 3 (machine_live_cap_lru): when live children on the machine > MaxLiveChildrenPerMachine (default 6),
//     least-recently-used idle children inactive for > LRUHibernateIdleMinutes (default 15 min)
//
// Roots (Depth == 0), resident leader/project managers, terminal nodes, already hibernated nodes, non-live nodes, and busy nodes are never selected.
func SelectHibernateCandidates(candidates []proto.SessionTreeHibernateCandidate, cfg proto.SessionTreeRuntimeConfig, now time.Time) []proto.SessionTreeHibernateDecision {
	norm := NormalizeRuntimeConfig(cfg)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	noOutputThresh := time.Duration(norm.StartupNoOutputMinutes) * time.Minute
	idleThresh := time.Duration(norm.IdleHibernateMinutes) * time.Minute
	lruIdleThresh := time.Duration(norm.LRUHibernateIdleMinutes) * time.Minute

	type ranked struct {
		dec      proto.SessionTreeHibernateDecision
		sortTime time.Time
	}

	var p1, p2, p3 []ranked
	liveChildren := 0
	for _, c := range candidates {
		n := c.Node
		if n.Observed || n.Resident || n.Depth <= 0 || n.Hibernated || n.Hibernating || !c.Live || n.Kind == proto.SessionTreeKindProject || IsProjectSessionID(n.SessionID) {
			continue
		}
		liveChildren++
		if c.Busy {
			continue
		}
		started := c.StartedAt
		if started.IsZero() {
			started = n.CreatedAt
		}
		lastAct := c.LastActivityAt
		if lastAct.IsZero() {
			lastAct = n.UpdatedAt
		}
		if lastAct.IsZero() {
			lastAct = started
		}
		baseDec := proto.SessionTreeHibernateDecision{
			NodeRef: n.EntityRef(),
			Machine: n.MachineID,
			Session: n.SessionID,
		}
		// (a) Started but never produced output for >= 30 min.
		if !c.HasOutput && !started.IsZero() {
			age := now.Sub(started)
			if age >= noOutputThresh {
				d := baseDec
				d.Priority = 1
				d.Reason = proto.HibernateReasonStartupNoOutput
				d.IdleFor = age
				p1 = append(p1, ranked{dec: d, sortTime: started})
				continue
			}
		}
		// (b) Idle > 120 min.
		if !lastAct.IsZero() {
			idleFor := now.Sub(lastAct)
			if idleFor > idleThresh {
				d := baseDec
				d.Priority = 2
				d.Reason = proto.HibernateReasonIdleTimeout
				d.IdleFor = idleFor
				p2 = append(p2, ranked{dec: d, sortTime: lastAct})
				continue
			}
			// Eligible for (c) if machine exceeds live child cap.
			if idleFor > lruIdleThresh {
				d := baseDec
				d.Priority = 3
				d.Reason = proto.HibernateReasonMachineLiveLRU
				d.IdleFor = idleFor
				p3 = append(p3, ranked{dec: d, sortTime: lastAct})
			}
		}
	}

	sortOldestFirst := func(list []ranked) {
		slices.SortFunc(list, func(a, b ranked) int {
			if c := a.sortTime.Compare(b.sortTime); c != 0 {
				return c
			}
			if c := cmp.Compare(a.dec.Machine, b.dec.Machine); c != 0 {
				return c
			}
			return cmp.Compare(a.dec.Session, b.dec.Session)
		})
	}
	sortOldestFirst(p1)
	sortOldestFirst(p2)
	sortOldestFirst(p3)

	maxReclaim := norm.MaxReclaimPerPass
	out := make([]proto.SessionTreeHibernateDecision, 0, maxReclaim)
	appendFrom := func(list []ranked, limit int) {
		for _, item := range list {
			if len(out) >= maxReclaim || limit <= 0 {
				return
			}
			out = append(out, item.dec)
			limit--
		}
	}

	appendFrom(p1, maxReclaim-len(out))
	appendFrom(p2, maxReclaim-len(out))

	// Only apply (c) when remaining live children after (a)+(b) still exceed MaxLiveChildrenPerMachine.
	remainingLive := liveChildren - len(out)
	if remainingLive > norm.MaxLiveChildrenPerMachine && len(out) < maxReclaim {
		excess := remainingLive - norm.MaxLiveChildrenPerMachine
		appendFrom(p3, min(excess, maxReclaim-len(out)))
	}
	return out
}
