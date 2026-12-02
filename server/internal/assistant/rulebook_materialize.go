package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Managed rulebook views (docs/assistant/rulebooks.md): a rulebook with materialize.enabled has a read-only copy on
// one computer, written by that computer's node (assistant.view_materialize, node/view_materialize.go) into the files
// its own configuration names for the target slug; the manager never sends a path. A copy follows the rulebook three
// ways, none of which calls a model:
//
//   - a write or a withdrawal schedules a push, rulebookViewDebounce later, so a burst of writes is one push;
//   - every rulebookViewCheckEvery the enabled rulebooks are rendered again, and one whose digest moved (a rule's
//     expires_at passed) is pushed; the first pass, at start, pushes each once, which the node skips when its file
//     already holds that digest;
//   - a push to a computer that is offline is kept as pending, and sent again when its node connects again.

var (
	// rulebookViewDebounce is how long after a rulebook's last change its view is pushed. A var for tests.
	rulebookViewDebounce = 2 * time.Second
	// rulebookViewCheckEvery is how often the views are checked for rules that expired. A var for tests.
	rulebookViewCheckEvery = 15 * time.Minute
)

// rulebookViewTimeout bounds one push.
const rulebookViewTimeout = 30 * time.Second

// Why a view is pushed: the commit message and the node's log say it.
const (
	rulebookViewChange    = "change"
	rulebookViewExpiry    = "expiry"
	rulebookViewReconnect = "reconnect"
)

// rulebookViews is the views' state: the debounce timers, what each computer was last sent, and the pushes waiting
// for a computer to connect again. It lives in memory: a manager that restarts pushes each view once more, which
// costs a node nothing when its file already holds it.
type rulebookViews struct {
	mu      sync.Mutex
	timers  map[string]*time.Timer         // rulebook slug → its pending debounced push
	sent    map[string]string              // rulebook slug → the digest of what its computer last confirmed
	pending map[string]map[string]struct{} // machine → rulebook slugs to push when it connects again
	conn    map[string]time.Time           // machine → when its node's current connection began, as last listed
	pushing sync.Mutex                     // one push at a time: two for one rulebook must not cross
	// push replaces pushRulebookView in tests; nil in production.
	push func(ctx context.Context, slug, reason string, force bool)
}

// pushView pushes rulebook slug's view (pushRulebookView, or the test's push).
func (s *Service) pushView(ctx context.Context, slug, reason string, force bool) {
	s.views.mu.Lock()
	push := s.views.push
	s.views.mu.Unlock()
	if push != nil {
		push(ctx, slug, reason, force)
		return
	}
	s.pushRulebookView(ctx, slug, reason, force)
}

// rulebookViewChanged schedules a push of rulebook slug's view, rulebookViewDebounce from now: called after each
// managed write or withdrawal, and when the rulebooks setting changes.
func (s *Service) rulebookViewChanged(slug string) {
	if slug == "" {
		return
	}
	v := &s.views
	v.mu.Lock()
	defer v.mu.Unlock()
	if s.running.Load() == nil && v.push == nil {
		return // not running (Run): the first check pushes every view when it starts
	}
	if v.timers == nil {
		v.timers = map[string]*time.Timer{}
	}
	if t := v.timers[slug]; t != nil {
		t.Reset(rulebookViewDebounce)
		return
	}
	v.timers[slug] = time.AfterFunc(rulebookViewDebounce, func() {
		v.mu.Lock()
		delete(v.timers, slug)
		v.mu.Unlock()
		ctx := context.Background()
		if p := s.running.Load(); p != nil {
			ctx = *p
		}
		if ctx.Err() != nil {
			return
		}
		s.pushView(ctx, slug, rulebookViewChange, true)
	})
}

// rulebookViewsChanged schedules a push of every rulebook's view (the rulebooks setting changed: a target, a
// computer or the rules' order may be new).
func (s *Service) rulebookViewsChanged(ctx context.Context) {
	for _, cfg := range s.LoadRulebooks(ctx) {
		if cfg.Materialize.Enabled {
			s.rulebookViewChanged(cfg.Slug)
		}
	}
}

// rulebookViewLoop checks the views every rulebookViewCheckEvery until ctx ends, first at once.
func (s *Service) rulebookViewLoop(ctx context.Context) {
	t := time.NewTicker(rulebookViewCheckEvery)
	defer t.Stop()
	for {
		s.checkRulebookViews(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// checkRulebookViews renders each enabled rulebook again and pushes the ones whose digest is not what their computer
// last confirmed: a rule that expired since, or a view never sent by this manager.
func (s *Service) checkRulebookViews(ctx context.Context) {
	for _, cfg := range s.LoadRulebooks(ctx) {
		if ctx.Err() != nil {
			return
		}
		if cfg.Materialize.Enabled {
			s.pushView(ctx, cfg.Slug, rulebookViewExpiry, false)
		}
	}
}

// rulebookViewsListed takes a node's session list: when its connection is a new one, the views waiting for that
// computer are pushed.
func (s *Service) rulebookViewsListed(ctx context.Context, d DeviceSessions) {
	if d.MachineID == "" || d.Connected.IsZero() {
		return
	}
	v := &s.views
	v.mu.Lock()
	if v.conn == nil {
		v.conn = map[string]time.Time{}
	}
	fresh := !d.Connected.Equal(v.conn[d.MachineID])
	v.conn[d.MachineID] = d.Connected
	var slugs []string
	if fresh {
		for slug := range v.pending[d.MachineID] {
			slugs = append(slugs, slug)
		}
		delete(v.pending, d.MachineID)
	}
	v.mu.Unlock()
	if len(slugs) == 0 {
		return
	}
	go func() {
		for _, slug := range slugs {
			s.pushView(context.WithoutCancel(ctx), slug, rulebookViewReconnect, true)
		}
	}()
}

// rulebookViewDigest is what identifies a view as sent: its computer, target and both texts.
func rulebookViewDigest(machine, target string, r assistantwire.RulebookRender) string {
	h := sha256.New()
	for _, part := range []string{machine, target, r.ActiveSHA256, r.HistoryMarkdown} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// pushRulebookView renders rulebook slug and has its computer write it, unless (force false) the computer already
// confirmed this very view. A computer that is offline gets it when it connects again (rulebookViewsListed).
func (s *Service) pushRulebookView(ctx context.Context, slug, reason string, force bool) {
	cfg, ok := s.rulebook(ctx, slug)
	if !ok || !cfg.Materialize.Enabled || cfg.Materialize.MachineID == "" || cfg.Materialize.TargetSlug == "" {
		return
	}
	s.views.pushing.Lock()
	defer s.views.pushing.Unlock()
	machine := string(cfg.Materialize.MachineID)
	// The owner's personal rules go only to the owner's own computer (as ownersPersonal decides for conversations).
	personal := machine == s.settings(ctx).MachineID
	entries, err := s.rulebookEntries(ctx, slug, personal)
	if err != nil {
		s.logf("rulebooks: view of %s not rendered: %v", slug, err)
		return
	}
	s.sendRulebookView(ctx, cfg, entries, time.Now(), reason, force)
}

// sendRulebookView renders cfg from entries at now and has its computer write it, unless (force false) the computer
// already confirmed this very view; one the computer cannot be reached for is kept as pending. The caller holds
// views.pushing.
func (s *Service) sendRulebookView(ctx context.Context, cfg assistantwire.RulebookConfig, entries []proto.AssistantEntry, now time.Time, reason string, force bool) {
	v := &s.views
	slug, machine := cfg.Slug, string(cfg.Materialize.MachineID)
	r := RenderRulebook(cfg, entries, now)
	digest := rulebookViewDigest(machine, cfg.Materialize.TargetSlug, r)
	v.mu.Lock()
	same := v.sent[slug] == digest
	v.mu.Unlock()
	if same && !force {
		return
	}
	req := assistantwire.ViewMaterializeRequest{
		TargetSlug:      cfg.Materialize.TargetSlug,
		Rev:             int64(len(entries)), // the ledger only grows: each write or withdrawal adds a record
		ActiveMarkdown:  r.ActiveMarkdown,
		ActiveSHA256:    r.ActiveSHA256,
		HistoryMarkdown: r.HistoryMarkdown,
		Reason:          reason,
	}
	cctx, cancel := context.WithTimeout(ctx, rulebookViewTimeout)
	defer cancel()
	var res assistantwire.ViewMaterializeResponse
	err := s.nodeCall(cctx, machine, assistantwire.MethodViewMaterialize, req, &res)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		if rulebookViewOffline(err) {
			if v.pending == nil {
				v.pending = map[string]map[string]struct{}{}
			}
			if v.pending[machine] == nil {
				v.pending[machine] = map[string]struct{}{}
			}
			v.pending[machine][slug] = struct{}{}
			return
		}
		s.logf("rulebooks: view of %s not written on its computer: %v", slug, err)
		return
	}
	if v.sent == nil {
		v.sent = map[string]string{}
	}
	v.sent[slug] = digest
	if res.ManualEditOverwritten {
		s.logf("rulebooks: view of %s had been edited by hand; the edit was kept as %s", slug, res.BackupPath)
	}
	if res.GitError != "" {
		s.logf("rulebooks: view of %s written, not committed: %s", slug, res.GitError)
	}
}

// rulebookViewOffline says whether err is a push that did not reach its computer, to send again when it connects.
func rulebookViewOffline(err error) bool {
	return errors.Is(err, apierr.ErrOffline) || errors.Is(err, ErrNoDevice) || errors.Is(err, rpc.ErrNotSent) ||
		errors.Is(err, context.DeadlineExceeded)
}
