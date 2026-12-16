package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/taskwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Attempts are only a read budget. Recovery and deduplication depend on the saved park and source receipt,
// never this process-local map or an Inbox collection cursor.
type parkReplyBook struct {
	running sync.Mutex
	asked   map[string]time.Time
}

func parkReplyBinding(e *ParkEvidence) bool {
	if e == nil || e.Kind != "person_reply" || e.Contact == nil || e.Reply == nil {
		return false
	}
	w := e.Reply
	if w.Source != "larkcli" || w.Brand != "feishu" && w.Brand != "lark" || w.AccountOpenID == w.PersonOpenID {
		return false
	}
	for _, id := range []string{w.AppID.String(), w.AccountOpenID.String(), w.PersonOpenID.String(), w.ChatID.String(), w.ThreadID.String(), w.RequestMessageID.String()} {
		if !parkReplyID(id) {
			return false
		}
	}
	return parkReplyURL(e.Contact.URL, *w) != ""
}

func parkReplyID(id string) bool {
	return id != "" && len(id) <= 200 && strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) < 0
}

// Only the source's exact topic AppLink can bind a reader. Request identity is checked again against the actual
// source message; a display name, generic chat link or arbitrary URL never chooses a person/topic.
func parkReplyURL(raw string, w connectorwire.LarkReplyWatch) string {
	u, err := url.Parse(raw)
	host := "applink.feishu.cn"
	if w.Brand == "lark" {
		host = "applink.larksuite.com"
	}
	if err != nil || u.Scheme != "https" || u.Host != host || u.User != nil || u.Path != "/client/thread/open" || u.Fragment != "" {
		return ""
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["open_chat_id"]) != 1 || connectorwire.LarkChatID(q.Get("open_chat_id")) != w.ChatID ||
		len(q["open_thread_id"]) != 1 || connectorwire.LarkThreadID(q.Get("open_thread_id")) != w.ThreadID {
		return ""
	}
	if ids, present := q["message_id"]; present && (len(ids) != 1 || connectorwire.LarkMessageID(ids[0]) != w.RequestMessageID) {
		return ""
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// The existing minute source pass owns these reads; no user request/snapshot waits for them and no new
// subscription, feature switch, source write or automatic external message is introduced.
func (s *Service) sweepParkRepliesBounded(now time.Time) {
	b := &s.parkReplies
	if !b.running.TryLock() {
		return
	}
	defer b.running.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	tasks := s.todosWhere(ctx, "*", func(t *Todo) bool {
		p := t.Supervision.parking()
		return t.DoneAt == nil && p != nil && p.WaitingOn == parkSomeoneElse && !p.At.IsZero() && parkReplyBinding(p.Evidence)
	})
	if b.asked == nil {
		b.asked = map[string]time.Time{}
	}
	active := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		active[t.ID] = true
	}
	for id := range b.asked {
		if !active[id] {
			delete(b.asked, id)
		}
	}
	slices.SortFunc(tasks, func(a, c Todo) int {
		return cmp.Or(b.asked[a.ID].Compare(b.asked[c.ID]), strings.Compare(a.ID, c.ID))
	})
	for _, t := range tasks[:min(4, len(tasks))] {
		if ctx.Err() != nil {
			return
		}
		if at := b.asked[t.ID]; !at.IsZero() && now.Sub(at) < time.Minute {
			continue
		}
		b.asked[t.ID] = now
		p := t.Supervision.parking()
		cctx, stop := context.WithTimeout(ctx, 8*time.Second)
		var receipt connectorwire.LarkReplyObservation
		err := s.appCall(cctx, AppConnectors, assistantwire.ConnectorsLarkReply, *p.Evidence.Reply, &receipt)
		stop()
		if err == nil {
			err = s.applyParkReply(ctx, t, receipt)
		}
		if err != nil {
			s.logf("task %s: read bound person reply: %v", t.ID, err)
		}
	}
}

func parkReplyMatches(p *TaskReview, o connectorwire.LarkReplyObservation) bool {
	if p == nil || p.At.IsZero() || p.WaitingOn != parkSomeoneElse || !parkReplyBinding(p.Evidence) || p.Reply != nil {
		return false
	}
	e, w := p.Evidence, *p.Evidence.Reply
	q, r := o.Request, o.Reply
	if o.Watch != w || o.CheckedAt.Before(p.At) || o.CheckedAt.After(time.Now()) || q.ID != w.RequestMessageID ||
		!parkReplyID(r.ID.String()) || r.ID == q.ID || e.Contact.Status != "sent" || e.Contact.SentAt.IsZero() ||
		r.SenderType != connectorwire.LarkSenderTypeUser || r.IDType != connectorwire.LarkSenderIDTypeOpenID || r.SenderID != connectorwire.LarkSenderID(w.PersonOpenID) ||
		r.AppID != "" || q.ChatID != w.ChatID || r.ChatID != w.ChatID || q.ThreadID != w.ThreadID || r.ThreadID != w.ThreadID {
		return false
	}
	askedByUser := q.SenderType == connectorwire.LarkSenderTypeUser && q.IDType == connectorwire.LarkSenderIDTypeOpenID && q.SenderID == connectorwire.LarkSenderID(w.AccountOpenID) && q.AppID == ""
	askedByBot := q.SenderType == connectorwire.LarkSenderTypeApp && q.SenderID != "" &&
		(q.IDType == connectorwire.LarkSenderIDTypeAppID && q.SenderID == connectorwire.LarkSenderID(w.AppID) || q.AppID == w.AppID)
	if !askedByUser && !askedByBot || parkReplyURL(q.URL, w) != parkReplyURL(e.Contact.URL, w) {
		return false
	}
	for _, m := range []connectorwire.LarkReplyMessage{q, r} {
		if m.At.IsZero() || !m.Before.After(m.At) || m.Before.Sub(m.At) > time.Minute || m.Before.After(o.CheckedAt) {
			return false
		}
	}
	// Source time is an interval, not a rounded instant. In particular a request/reply in the park's own
	// ambiguous minute cannot establish that it was already sent / arrived afterwards.
	return !e.Contact.SentAt.Before(q.At) && e.Contact.SentAt.Before(q.Before) && !q.Before.After(p.At) &&
		r.At.After(p.At) && !r.At.Before(q.Before)
}

func (s *Service) applyParkReply(ctx context.Context, t Todo, o connectorwire.LarkReplyObservation) error {
	held := t.Supervision.parking()
	if !parkReplyMatches(held, o) {
		return nil
	}
	// Completion/deletion and the ledger transition must not pass each other between the recheck and commit.
	// This is the same todo-write -> supervision-write order used by task updates.
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	v, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		p := v.parking()
		cur, ok := s.todoNow(t.ID)
		if !ok || cur.DoneAt != nil || p == nil || !p.At.Equal(held.At) || !parkReplyMatches(p, o) {
			return false
		}
		receipt := o
		p.Reply = &receipt
		v.State = reviewPending
		return true
	})
	if err != nil {
		return err
	}
	if changed {
		s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: reviewKey(&v), ParkWake: true,
			Detail: fmt.Sprintf("The named person replied in the bound Lark topic: %s (message %s). This is a source reply, not an owner decision or Agent delivery.",
				held.Evidence.Contact.URL, o.Reply.ID)})
	}
	return nil
}

// ---- task watches (docs/assistant/task-watches.md): the assistant side of package taskwatch ----

// taskWatchEvery is the least time between two reads of one task watch.
var taskWatchEvery = time.Minute

// sigTaskWatch: a task watch bound to an unparked task (or a task parked on something else) saw a change.
const sigTaskWatch = "task_watch"

// parkWakeSources are the parked-task wake sources the minute source pass runs, in order. The GitHub PR terminal
// event and the park's date keep their own passes (sweepPRStatusesBounded, parkedDueSignal); every other external
// wake is a taskwatch.Provider served by the task_watch source.
func (s *Service) parkWakeSources() taskwatch.WakeSources {
	return taskwatch.WakeSources{
		taskwatch.NewWakeSource("person_reply", s.sweepParkRepliesBounded),
		taskwatch.NewWakeSource("task_watch", s.sweepTaskWatchesBounded),
	}
}

func (s *Service) sweepTaskWatchesBounded(time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	s.taskWatches().Sweep(ctx)
}

// taskWatches is the engine over the current store, with the built-in providers and the configured command providers.
func (s *Service) taskWatches() taskwatch.Engine {
	st, _ := s.store().(taskwatch.Store)
	commands := func() []taskwatch.CommandConfig {
		cfg, err := s.readRepositoryConfig()
		if err != nil {
			return nil
		}
		return taskwatch.ValidCommands(cfg.WatchProviders, s.logf)
	}
	reg := taskwatch.NewRegistry(
		taskwatch.NewLarkThread(s.readWatchedTopic, watchedTopicLink),
		taskwatch.NewMRStatus(s.readWatchedMR, commands, nil),
		taskwatch.NewExtension(commands, nil),
	)
	return taskwatch.NewEngine(st, reg, taskWatchHost{s}).WithInterval(taskWatchEvery)
}

func (s *Service) readWatchedTopic(ctx context.Context, w connectorwire.LarkTopicWatch) (connectorwire.LarkTopicObservation, error) {
	var o connectorwire.LarkTopicObservation
	rctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	err := s.appCall(rctx, AppConnectors, assistantwire.ConnectorsLarkTopic, w, &o)
	return o, err
}

func watchedTopicLink(id connectorwire.LarkTopicIdentity, chat, thread, message string) string {
	host := map[string]string{"feishu": "applink.feishu.cn", "lark": "applink.larksuite.com"}[id.Brand]
	if host == "" {
		return ""
	}
	q := url.Values{"open_chat_id": {chat}, "open_thread_id": {thread}, "message_id": {message}}
	return "https://" + host + "/client/thread/open?" + q.Encode()
}

// readWatchedMR reads a request through the built-in code hosts: GitHub's forge (state, checks, review), GitLab
// (state, head pipeline, approvals), or the repository provider claiming the host (state only).
func (s *Service) readWatchedMR(ctx context.Context, link string) (taskwatch.MRSnapshot, error) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if m := ciPRURL.FindStringSubmatch(link); m != nil {
		f, ok := s.forge().(prStatusForge)
		n, err := strconv.Atoi(m[2])
		if !ok || err != nil {
			return taskwatch.MRSnapshot{}, errReviewUnsupported
		}
		st, err := f.PRStatus(cctx, m[1], n)
		if err != nil {
			return taskwatch.MRSnapshot{}, err
		}
		return taskwatch.MRSnapshot{State: st.State, HeadSHA: st.HeadOID, CI: st.Checks, Review: st.Review, Approvals: -1}, nil
	}
	h, _ := s.codeHostFor(link)
	if h == nil {
		return taskwatch.MRSnapshot{}, errors.New("no code host reads this request")
	}
	if gl, ok := h.(gitlabHost); ok {
		return gl.mrSnapshot(cctx, link)
	}
	st, err := h.ReviewStatus(cctx, link)
	if err != nil {
		return taskwatch.MRSnapshot{}, fmt.Errorf("%s: %w", h.Name(), err)
	}
	return taskwatch.MRSnapshot{State: st.State, HeadSHA: st.HeadSHA, Approvals: -1}, nil
}

// taskWatchHost lends the engine the task facts and the two routes.
type taskWatchHost struct{ s *Service }

func (h taskWatchHost) TaskOpen(_ context.Context, id string) bool {
	t, ok := h.s.todoNow(id)
	return ok && taskOpen(t)
}

func (h taskWatchHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

// WakePark ends the task's park when it waits on w, as a bound person reply does (applyParkReply): the pending-review
// transition and the event are committed together, and a park that already recorded this event is not woken twice.
func (h taskWatchHost) WakePark(ctx context.Context, w taskwatch.Watch, e taskwatch.Event) (bool, error) {
	s := h.s
	t, ok := s.todoNow(string(w.TodoID))
	if !ok || !taskOpen(t) {
		return false, nil
	}
	held := t.Supervision.parking()
	if held == nil || held.Evidence == nil || held.Evidence.WatchID != string(w.ID) {
		r := t.Supervision.latestWatchWake()
		return r != nil && r.WatchWake.Key == e.Key, nil // a crash after the wake, before the delivery mark
	}
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	v, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		p := v.parking()
		cur, ok := s.todoNow(t.ID)
		if !ok || !taskOpen(cur) || p == nil || !p.At.Equal(held.At) || p.Evidence == nil || p.Evidence.WatchID != string(w.ID) || p.WatchWake != nil {
			return false
		}
		ev := e
		p.WatchWake = &ev
		v.State = reviewPending
		return true
	})
	if err != nil {
		return false, err
	}
	if changed {
		s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: reviewKey(&v), ParkWake: true, Detail: taskwatch.WakeDetail(w, e)})
		return true, nil
	}
	r := v.latestWatchWake() // re-parked meanwhile: the supervisor is told instead (false), unless this event woke it
	return r != nil && r.WatchWake.Key == e.Key, nil
}

func (v *Supervision) latestWatchWake() *TaskReview {
	if v == nil || len(v.Reviews) == 0 {
		return nil
	}
	if r := &v.Reviews[len(v.Reviews)-1]; r.WatchWake != nil {
		return r
	}
	return nil
}

// Notify routes e to the task's supervisor; the event key is the signal key, so the supervision dedup tells it once.
func (h taskWatchHost) Notify(_ context.Context, w taskwatch.Watch, e taskwatch.Event) error {
	t, ok := h.s.todoNow(string(w.TodoID))
	if !ok || !taskOpen(t) {
		return nil
	}
	h.s.signal(superviseSignal{Todo: t.ID, Kind: sigTaskWatch, Key: e.Key, Detail: taskwatch.NotifyDetail(w, e)})
	return nil
}

func (s *Service) taskWatchDigestEntry(_ context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || !taskOpen(t) {
		return prompts.SuperviseEntry{}, false, false
	}
	return prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: g.Kind, Detail: g.Detail, Link: todoLink(web, t.ID), Quiet: t.Quiet}, true, false
}

// admitParkWatch resolves a park's task watch before the park is written: an inline spec is bound now (and replaced by
// its id), an id must name an active watch of this task.
func (s *Service) admitParkWatch(ctx context.Context, t Todo, by string, e *ParkEvidence) error {
	if e == nil || e.WatchID == "" && e.Watch == nil {
		return nil
	}
	eng := s.taskWatches()
	if e.Watch != nil {
		w, _, err := eng.Bind(ctx, t.ID, by, *e.Watch)
		if err != nil {
			return fmt.Errorf("parked is refused: evidence.watch: %w", err)
		}
		e.WatchID, e.Watch = string(w.ID), nil
		if e.Target == "" {
			e.Target = w.Kind + " " + w.TargetKey
		}
		return nil
	}
	w, err := eng.Get(ctx, t.ID, e.WatchID)
	if err != nil || w.Status != "active" {
		return fmt.Errorf("parked is refused: evidence.watch_id %q is not an active watch of task %s (task_watch list)", e.WatchID, t.ID)
	}
	return nil
}

func (s *Service) taskWatchTools(ctx context.Context) []proto.Tool {
	return localizedMCPTools(toolsNamed([]string{taskwatch.ToolName}), s.toolLanguage(ctx))
}

func (s *Service) toolTaskWatch(ctx context.Context, self string, args json.RawMessage) (string, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	return s.taskWatches().RunTool(ctx, self, args, func(id string) error {
		t, ok := s.todoNow(id)
		if !ok {
			return fmt.Errorf("no task %s", id)
		}
		if !taskOpen(t) {
			return fmt.Errorf("task %s is closed", id)
		}
		return nil
	})
}
