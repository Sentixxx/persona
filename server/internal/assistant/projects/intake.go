package projects

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// The intake patrol: every few minutes each live project's manager is told about the project's unclaimed Issues
// (open, in the to-do section, no active Agent, no hand-off, not waiting for the owner), so the owner only files
// Issues. The manager judges each and delegates it to an Agent; it never does the work itself. One
// Issue is repeated to its manager at most once per cooldown, whatever happens to it meanwhile, so a manager that
// edits an Issue it cannot take yet is not woken again by its own edit.

const (
	intakeSetting = "assistant.project_intake"

	intakeDefaultInterval = 5
	intakeDefaultCooldown = 120
	intakeDefaultMax      = 8
	intakeMaxInterval     = 24 * 60
	intakeMinCooldown     = 5
	intakeMaxCooldown     = 7 * 24 * 60
	intakeMaxIssues       = 50
	intakeNotesLimit      = 200
	intakeRunTimeout      = 2 * time.Minute
)

// intakeWakeFunc delivers text to project p's manager, once per onceID.
type intakeWakeFunc func(ctx context.Context, p assistantwire.ProjectRecord, onceID, text string) error

type intakeBook struct {
	run         sync.Mutex // one patrol at a time
	mu          sync.Mutex
	settings    *assistantwire.ProjectIntakeSettings // the store-less fallback
	failedUntil map[assistantwire.ProjectID]time.Time
	kick        chan struct{}
	wake        intakeWakeFunc // tests replace the delivery
	ledger      intakeLedger   // the store-less fallback of project_intake_wakes
}

// intakeStore is where the patrol's ledger lives: Postgres, or intakeLedger without it.
type intakeStore interface {
	ProjectIntakeWakes(context.Context, assistantwire.ProjectID) (map[string]db.ProjectIntakeWake, error)
	RecordProjectIntakeWakes(context.Context, assistantwire.ProjectID, []db.ProjectIntakeWake) error
}

func (c *Component) intakeStore() intakeStore {
	if st, ok := c.host.Store().(interface{ Projects() db.ProjectStore }); ok {
		return st.Projects()
	}
	return &c.intake.ledger
}

type intakeLedger struct {
	mu    sync.Mutex
	wakes map[assistantwire.ProjectID]map[string]db.ProjectIntakeWake
}

func (l *intakeLedger) ProjectIntakeWakes(_ context.Context, project assistantwire.ProjectID) (map[string]db.ProjectIntakeWake, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return maps.Clone(l.wakes[project]), nil
}

func (l *intakeLedger) RecordProjectIntakeWakes(_ context.Context, project assistantwire.ProjectID, wakes []db.ProjectIntakeWake) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.wakes == nil {
		l.wakes = map[assistantwire.ProjectID]map[string]db.ProjectIntakeWake{}
	}
	if l.wakes[project] == nil {
		l.wakes[project] = map[string]db.ProjectIntakeWake{}
	}
	for _, w := range wakes {
		l.wakes[project][w.TodoID] = w
	}
	return nil
}

type intakePlan struct {
	on       bool
	interval time.Duration
	cooldown time.Duration
	max      int
}

func validIntakeSettings(s assistantwire.ProjectIntakeSettings) bool {
	return s.IntervalMinutes >= 0 && s.IntervalMinutes <= intakeMaxInterval &&
		(s.CooldownMinutes == 0 || s.CooldownMinutes >= intakeMinCooldown && s.CooldownMinutes <= intakeMaxCooldown) &&
		s.MaxIssuesPerWake >= 0 && s.MaxIssuesPerWake <= intakeMaxIssues
}

func planOf(s assistantwire.ProjectIntakeSettings) intakePlan {
	or := func(v, def int) int {
		if v > 0 {
			return v
		}
		return def
	}
	return intakePlan{on: !s.Disabled, interval: time.Duration(or(s.IntervalMinutes, intakeDefaultInterval)) * time.Minute,
		cooldown: time.Duration(or(s.CooldownMinutes, intakeDefaultCooldown)) * time.Minute, max: or(s.MaxIssuesPerWake, intakeDefaultMax)}
}

// IntakeSettings reads the patrol's saved settings (zero values mean the defaults).
func (c *Component) IntakeSettings(ctx context.Context) (assistantwire.ProjectIntakeSettings, error) {
	var out assistantwire.ProjectIntakeSettings
	if st := c.host.Store(); st != nil {
		_, err := st.Setting(ctx, intakeSetting, &out)
		return out, err
	}
	c.intake.mu.Lock()
	defer c.intake.mu.Unlock()
	if c.intake.settings != nil {
		out = *c.intake.settings
	}
	return out, nil
}

// SaveIntakeSettings validates and saves the patrol's settings; the running patrol picks them up on its next turn.
func (c *Component) SaveIntakeSettings(ctx context.Context, s assistantwire.ProjectIntakeSettings) error {
	if !validIntakeSettings(s) {
		return errIssueInput
	}
	if st := c.host.Store(); st != nil {
		if err := st.PutSetting(ctx, intakeSetting, s); err != nil {
			return err
		}
	} else {
		c.intake.mu.Lock()
		c.intake.settings = &s
		c.intake.mu.Unlock()
	}
	c.KickIntake()
	return nil
}

func (c *Component) kickChan() chan struct{} {
	c.intake.mu.Lock()
	defer c.intake.mu.Unlock()
	if c.intake.kick == nil {
		c.intake.kick = make(chan struct{}, 1)
	}
	return c.intake.kick
}

// KickIntake asks the running patrol for a turn now (a new Issue, changed settings); it never blocks.
func (c *Component) KickIntake() {
	select {
	case c.kickChan() <- struct{}{}:
	default:
	}
}

// RunIntakePatrol runs the patrol until ctx ends. standby reports a mesh member, whose center patrols instead.
func (c *Component) RunIntakePatrol(ctx context.Context, standby func() bool) {
	kick := c.kickChan()
	for {
		settings, err := c.IntakeSettings(ctx)
		if err != nil {
			c.host.Logf("project intake: settings: %v", err)
		}
		t := time.NewTimer(planOf(settings).interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-kick:
			t.Stop()
		case <-t.C:
		}
		if standby != nil && standby() {
			continue
		}
		run, cancel := context.WithTimeout(ctx, intakeRunTimeout)
		if _, err := c.intakePatrol(run, time.Now().UTC()); err != nil && !errors.Is(err, context.Canceled) {
			c.host.Logf("project intake: %v", err)
		}
		cancel()
	}
}

// intakeCandidate is an Issue nobody took on yet: in the to-do section (not someday, not a question that can wait),
// with no active Agent and no hand-off sent or pending.
func intakeCandidate(iv projectIssue) bool {
	if iv.Status != backlog || iv.section != assistantwire.TodoBoardSectionKeyTodo || iv.DispatchedAt != nil ||
		iv.DeliveryPending || iv.AssigneeKind != noAssignee {
		return false
	}
	return !slices.ContainsFunc(iv.Runs, func(run issueRun) bool { return !isDormantIssueRun(run) })
}

func intakeRevision(iv projectIssue) string {
	return strconv.FormatInt(iv.UpdatedAt.UnixNano(), 10)
}

// intakePatrol tells each live project's manager about the project's unclaimed Issues outside their cooldown, and
// returns the Issues it told about by project. A failed delivery is retried after a quarter of the cooldown.
func (c *Component) intakePatrol(ctx context.Context, now time.Time) (map[assistantwire.ProjectID][]string, error) {
	if !c.intake.run.TryLock() {
		return nil, nil
	}
	defer c.intake.run.Unlock()
	settings, err := c.IntakeSettings(ctx)
	if err != nil {
		return nil, err
	}
	plan := planOf(settings)
	if !plan.on || !c.host.TodosLoaded() {
		return nil, nil
	}
	list, err := c.projectStore().ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	ws, err := c.readIssueWorkspace(ctx, true)
	if err != nil {
		return nil, err
	}
	out := map[assistantwire.ProjectID][]string{}
	for _, p := range list {
		if retiredProject(p) || c.intakeHeld(p.ID, now) {
			continue
		}
		var candidates []projectIssue
		for _, iv := range ws.Issues[string(p.ID)] {
			if intakeCandidate(iv) {
				candidates = append(candidates, iv)
			}
		}
		if len(candidates) == 0 {
			continue
		}
		told, err := c.intakeProject(ctx, p, candidates, plan, now)
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			c.host.Logf("project intake %s: %v", p.ID, err)
			c.intake.mu.Lock()
			if c.intake.failedUntil == nil {
				c.intake.failedUntil = map[assistantwire.ProjectID]time.Time{}
			}
			c.intake.failedUntil[p.ID] = now.Add(plan.cooldown / 4)
			c.intake.mu.Unlock()
			continue
		}
		if len(told) > 0 {
			out[p.ID] = told
		}
	}
	return out, nil
}

func (c *Component) intakeHeld(id assistantwire.ProjectID, now time.Time) bool {
	c.intake.mu.Lock()
	defer c.intake.mu.Unlock()
	return now.Before(c.intake.failedUntil[id])
}

func (c *Component) intakeProject(ctx context.Context, p assistantwire.ProjectRecord, candidates []projectIssue, plan intakePlan, now time.Time) ([]string, error) {
	store := c.intakeStore()
	wakes, err := store.ProjectIntakeWakes(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	candidates = slices.DeleteFunc(candidates, func(iv projectIssue) bool {
		w, ok := wakes[iv.ID]
		return ok && now.Sub(w.WokenAt) < plan.cooldown
	})
	if len(candidates) == 0 {
		return nil, nil
	}
	slices.SortFunc(candidates, func(a, b projectIssue) int {
		if n := a.CreatedAt.Compare(b.CreatedAt); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	more := max(0, len(candidates)-plan.max)
	candidates = candidates[:min(len(candidates), plan.max)]
	data := prompts.ProjectIntake{Language: string(c.host.Lang(ctx)), ProjectID: string(p.ID), Project: p.Name, More: more}
	ids := make([]string, 0, len(candidates))
	record := make([]db.ProjectIntakeWake, 0, len(candidates))
	sum := sha256.New()
	sum.Write([]byte(p.ID))
	for _, iv := range candidates {
		data.Issues = append(data.Issues, prompts.ProjectIntakeIssue{ID: iv.ID, Title: oneLine(iv.Title, boardSummaryLimit), Notes: oneLine(iv.Notes, intakeNotesLimit)})
		rev := intakeRevision(iv)
		ids = append(ids, iv.ID)
		record = append(record, db.ProjectIntakeWake{TodoID: iv.ID, Revision: rev, WokenAt: now})
		sum.Write([]byte("\x00" + iv.ID + "@" + rev))
	}
	// The same Issues at the same revisions in the same cooldown window are one delivery, even across a retry.
	sum.Write([]byte("\x00" + strconv.FormatInt(now.UnixNano()/int64(plan.cooldown), 10)))
	onceID := "project-intake:" + hex.EncodeToString(sum.Sum(nil)[:12])
	wake := c.intake.wake
	if wake == nil {
		wake = c.wakeProjectManager
	}
	if err := wake(ctx, p, onceID, prompts.ProtectUserMessage(prompts.RenderProjectIntake(data))); err != nil {
		return nil, err
	}
	return ids, store.RecordProjectIntakeWakes(ctx, p.ID, record)
}

// wakeProjectManager starts or resumes the project's manager and sends it text once.
func (c *Component) wakeProjectManager(ctx context.Context, p assistantwire.ProjectRecord, onceID, text string) error {
	n, err := c.activateProject(ctx, p)
	if err != nil {
		return err
	}
	machine := sessiontree.RuntimeMachine(n)
	if machine == "" || n.ResumeHandle == "" {
		return errIssueTarget
	}
	if d, ok := c.host.Device(ctx, machine); !ok || !d.Reachable {
		return errIssueTarget
	}
	return c.host.SendAgentEventText(ctx, machine, n.ResumeHandle, onceID, text)
}

func (c *Component) intakeSettingsGetRoute(w http.ResponseWriter, r *http.Request) {
	s, err := c.IntakeSettings(r.Context())
	if err != nil {
		c.writeBoardError(w, err)
		return
	}
	c.writeIntakeSettings(w, s)
}

func (c *Component) intakeSettingsPutRoute(w http.ResponseWriter, r *http.Request) {
	var in assistantwire.ProjectIntakeSettings
	if err := decodeOptionalBody(w, r, &in, 4<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	if err := c.SaveIntakeSettings(r.Context(), in); err != nil {
		c.writeBoardError(w, err)
		return
	}
	c.writeIntakeSettings(w, in)
}

// writeIntakeSettings answers the saved settings and the values in effect.
func (c *Component) writeIntakeSettings(w http.ResponseWriter, s assistantwire.ProjectIntakeSettings) {
	plan := planOf(s)
	apierr.WriteJSON(w, map[string]any{"settings": s, "effective": map[string]any{
		"enabled": plan.on, "interval_minutes": int(plan.interval / time.Minute),
		"cooldown_minutes": int(plan.cooldown / time.Minute), "max_issues_per_wake": plan.max,
	}})
}
