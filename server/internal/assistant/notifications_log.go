package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Durable log of notify_user and scheduled-task push records persisted in manager Postgres settings
// (`assistant.notifications`). Bounded by count and age so clients can display a unified timeline
// even when push grading is off or a scheduled task's conversation is not listed in sidebar Recent.

const (
	notificationsKey          = "assistant.notifications"
	maxNotificationRecords    = 200
	defaultNotificationLimit  = 100
	maxNotificationAge        = 30 * 24 * time.Hour
	maxNotificationTitleRunes = 160
	maxNotificationBodyRunes  = 600
	runNotificationPrefix     = "run:"
	// runNotificationDedupAfter spans runWatchTimeout (30m) plus doneDelay/jitter so notifications
	// emitted late in a long routine turn still correlate to their ScheduleRun.
	runNotificationDedupAfter = runWatchTimeout + 5*time.Minute
)

var errNotificationsUnavailable = errors.New("assistant notifications unavailable")

type persistedNotifications struct {
	Items     []assistantwire.NotificationRecord `json:"items"`
	AckedRuns map[string]time.Time               `json:"acked_runs,omitempty"`
}

type notificationBook struct {
	mu        sync.Mutex
	loaded    bool
	items     []assistantwire.NotificationRecord
	ackedRuns map[string]time.Time
	claims    map[string]bool
}

type notificationEntry struct {
	id                string
	kind              assistantwire.NotificationKind
	source            string
	title             string
	body              string
	at                time.Time
	machineID         string
	sessionID         string
	conversationTitle string
	todoID            string
	taskID            string
	taskTitle         string
	runID             string
	runStatus         assistantwire.NotificationRunStatus
	space             string
	held              bool
	heldReason        string
}

func (s *Service) notificationRoutes() {
	s.handle("GET /api/v1/assistant/notifications", s.listNotifications)
	s.handle("POST /api/v1/assistant/notifications/{id}/ack", s.ackNotification)
}

func normalizeNotificationAck(ack assistantwire.NotificationAck) assistantwire.NotificationAck {
	if ack.State != "" {
		return ack
	}
	if !ack.At.IsZero() {
		return assistantwire.HandledNotificationAck(ack.At)
	}
	return assistantwire.UnhandledNotificationAck()
}

// loadNotificationsLocked reads persisted notifications from Postgres once per process (retrying after a failed read).
func (s *Service) loadNotificationsLocked(ctx context.Context) error {
	if s.notifs.loaded {
		return nil
	}
	if s.store() == nil {
		s.notifs.loaded = true
		return nil
	}
	var saved persistedNotifications
	found, err := s.store().Setting(ctx, notificationsKey, &saved)
	if err != nil {
		return err
	}
	if found {
		for i := range saved.Items {
			saved.Items[i].Ack = normalizeNotificationAck(saved.Items[i].Ack)
		}
		s.notifs.items = saved.Items
		if len(saved.AckedRuns) > 0 {
			s.notifs.ackedRuns = saved.AckedRuns
		}
	}
	s.notifs.loaded = true
	return nil
}

// saveNotificationsLocked prunes stale entries and persists the bounded notification book.
// Refuses to write while unloaded so a failed initial read can never overwrite persisted history.
func (s *Service) saveNotificationsLocked(ctx context.Context, now time.Time) error {
	if !s.notifs.loaded {
		return errNotificationsUnavailable
	}
	cutoff := now.Add(-maxNotificationAge)
	s.notifs.items = slices.DeleteFunc(s.notifs.items, func(it assistantwire.NotificationRecord) bool {
		return !it.At.IsZero() && it.At.Before(cutoff)
	})
	if len(s.notifs.items) > maxNotificationRecords {
		s.notifs.items = append([]assistantwire.NotificationRecord(nil), s.notifs.items[len(s.notifs.items)-maxNotificationRecords:]...)
	}
	for id, at := range s.notifs.ackedRuns {
		if at.Before(cutoff) {
			delete(s.notifs.ackedRuns, id)
		}
	}
	if s.store() == nil {
		return nil
	}
	return s.store().PutSetting(ctx, notificationsKey, persistedNotifications{
		Items:     s.notifs.items,
		AckedRuns: s.notifs.ackedRuns,
	})
}

// scheduledTaskForSession returns the scheduled task (id, title) whose own conversation is session, if any.
func (s *Service) scheduledTaskForSession(ctx context.Context, machine, session string) (id, title string, ok bool) {
	if session == "" {
		return "", "", false
	}
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return "", "", false
	}
	defer sc.mu.Unlock()
	l := s.lang(ctx)
	for _, t := range sc.tasks {
		if t.RunSessionID == session && (machine == "" || t.RunMachineID == "" || t.RunMachineID == machine) {
			return t.ID, t.labelIn(l), true
		}
	}
	return "", "", false
}

func scheduleRunEligible(run ScheduleRun) bool {
	return run.ID != "" && !run.OwnerSkipped && !run.ConditionSkipped && !run.Ended && run.Status != runSkipped
}

func scheduleRunMatchesSession(run ScheduleRun, machine, session string) bool {
	if session == "" || run.SessionID != session {
		return false
	}
	return machine == "" || run.MachineID == "" || run.MachineID == machine
}

// scheduleRunForSession returns the latest executed ScheduleRun in (machine, session) that
// owns a turn starting at turnStart (when known) and finishing or notifying at at.
func (s *Service) scheduleRunForSession(ctx context.Context, machine, session string, turnStart, at time.Time) (ScheduleRun, bool) {
	if session == "" {
		return ScheduleRun{}, false
	}
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return ScheduleRun{}, false
	}
	defer sc.mu.Unlock()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	ref := at
	if !turnStart.IsZero() {
		ref = turnStart
	}
	var best ScheduleRun
	found := false
	for _, run := range sc.runs {
		if !scheduleRunEligible(run) || run.At.IsZero() || !scheduleRunMatchesSession(run, machine, session) {
			continue
		}
		if run.At.After(ref.Add(reportLead)) {
			continue
		}
		matched := false
		if !turnStart.IsZero() && turnStart.Sub(run.At) <= reportSlack {
			matched = true
		} else if delta := at.Sub(run.At); delta >= -reportLead && delta <= runNotificationDedupAfter {
			matched = true
		}
		if !matched {
			continue
		}
		if !found || run.At.After(best.At) {
			best = run
			found = true
		}
	}
	return best, found
}

// recordNotification appends a notify_user or scheduled-task push record to the durable log and broadcasts an update.
func (s *Service) recordNotification(ctx context.Context, in notificationEntry) {
	title := clip(strings.TrimSpace(in.title), maxNotificationTitleRunes)
	body := clip(strings.TrimSpace(in.body), maxNotificationBodyRunes)
	if title == "" && body == "" {
		return
	}
	id := in.id
	if id == "" {
		id = "ntf_" + randomHex(8)
	}
	at := in.at.UTC()
	if in.at.IsZero() {
		at = time.Now().UTC()
	}
	todoID := in.todoID
	if todoID == "" && in.machineID != "" && in.sessionID != "" {
		if t, ok := s.todoOfSession(ctx, in.machineID, in.sessionID); ok {
			todoID = t.ID
		}
	}
	taskID, taskTitle := in.taskID, in.taskTitle
	if (taskID == "" || taskTitle == "") && in.sessionID != "" {
		if tid, title, ok := s.scheduledTaskForSession(ctx, in.machineID, in.sessionID); ok {
			if taskID == "" {
				taskID = tid
			}
			if taskTitle == "" {
				taskTitle = title
			}
		}
	}
	runID, runStatus := in.runID, in.runStatus
	if runID == "" && taskID != "" && in.sessionID != "" {
		if run, ok := s.scheduleRunForSession(ctx, in.machineID, in.sessionID, time.Time{}, at); ok {
			runID = run.ID
			if runStatus == "" {
				if st := assistantwire.NotificationRunStatus(run.Status); st.Valid() {
					runStatus = st
				}
			}
		}
	}
	convTitle := in.conversationTitle
	if convTitle == "" && in.machineID != "" && in.sessionID != "" {
		if c, ok := s.session(ctx, in.machineID, in.sessionID); ok && strings.TrimSpace(c.Title) != "" {
			convTitle = clip(strings.TrimSpace(c.Title), maxNotificationTitleRunes)
		}
	}

	rec := assistantwire.NotificationRecord{
		ID:                assistantwire.NotificationID(id),
		Kind:              in.kind,
		Source:            in.source,
		Title:             title,
		Body:              body,
		At:                at,
		MachineID:         wireids.MachineID(in.machineID),
		SessionID:         wireids.SessionID(in.sessionID),
		ConversationTitle: convTitle,
		TodoID:            wireids.TodoID(todoID),
		TaskID:            assistantwire.ScheduledTaskID(taskID),
		TaskTitle:         clip(strings.TrimSpace(taskTitle), maxNotificationTitleRunes),
		RunID:             assistantwire.ScheduleRunID(runID),
		RunStatus:         runStatus,
		Space:             in.space,
		Held:              in.held,
		HeldReason:        in.heldReason,
		Ack:               assistantwire.UnhandledNotificationAck(),
	}

	s.notifs.mu.Lock()
	if err := s.loadNotificationsLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		s.logf("assistant: load notifications: %v", err)
		return
	}
	if idx := slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.ID == rec.ID }); idx >= 0 {
		if !rec.Ack.Handled() && s.notifs.items[idx].Ack.Handled() {
			rec.Ack = s.notifs.items[idx].Ack
		}
		s.notifs.items[idx] = rec
	} else {
		s.notifs.items = append(s.notifs.items, rec)
	}
	if err := s.saveNotificationsLocked(ctx, rec.At); err != nil {
		s.logf("assistant: save notifications: %v", err)
	}
	s.notifs.mu.Unlock()
	s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
}

func sessionRunBounds(runs []ScheduleRun, target ScheduleRun) (prevAt, nextAt time.Time) {
	if target.SessionID == "" || target.At.IsZero() {
		return time.Time{}, time.Time{}
	}
	for _, other := range runs {
		if other.ID == target.ID || !scheduleRunEligible(other) || other.At.IsZero() {
			continue
		}
		if !scheduleRunMatchesSession(other, target.MachineID, target.SessionID) {
			continue
		}
		if other.At.Before(target.At) {
			if prevAt.IsZero() || other.At.After(prevAt) {
				prevAt = other.At
			}
		} else if other.At.After(target.At) {
			if nextAt.IsZero() || other.At.Before(nextAt) {
				nextAt = other.At
			}
		}
	}
	return prevAt, nextAt
}

func notificationCoversRun(items []assistantwire.NotificationRecord, run ScheduleRun, prevRunAt, nextRunAt time.Time) bool {
	for _, it := range items {
		if run.ID != "" && string(it.RunID) == run.ID {
			return true
		}
		// A notification explicitly linked to a different run never masks this run.
		if it.RunID != "" {
			continue
		}
		if run.SessionID == "" || string(it.SessionID) != run.SessionID || run.At.IsZero() || it.At.IsZero() {
			continue
		}
		if run.MachineID != "" && it.MachineID != "" && string(it.MachineID) != run.MachineID {
			continue
		}
		delta := it.At.Sub(run.At)
		if delta < -reportLead || delta > runNotificationDedupAfter {
			continue
		}
		if !nextRunAt.IsZero() && !it.At.Before(nextRunAt) {
			continue
		}
		if delta < 0 && !prevRunAt.IsZero() && !it.At.Before(prevRunAt) {
			continue
		}
		return true
	}
	return false
}

func runToNotification(run ScheduleRun, acked map[string]time.Time) assistantwire.NotificationRecord {
	ack := assistantwire.UnhandledNotificationAck()
	if at, ok := acked[run.ID]; ok && !at.IsZero() {
		ack = assistantwire.HandledNotificationAck(at)
	}
	return assistantwire.NotificationRecord{
		ID:        assistantwire.NotificationID(runNotificationPrefix + run.ID),
		Kind:      assistantwire.NotificationKindRoutinePush,
		Source:    "schedule_run",
		Title:     clip(strings.TrimSpace(run.Title), maxNotificationTitleRunes),
		Body:      clip(strings.TrimSpace(run.Error), maxNotificationBodyRunes),
		At:        run.At.UTC(),
		MachineID: wireids.MachineID(run.MachineID),
		SessionID: wireids.SessionID(run.SessionID),
		TaskID:    assistantwire.ScheduledTaskID(run.RefID),
		TaskTitle: clip(strings.TrimSpace(run.Title), maxNotificationTitleRunes),
		RunID:     assistantwire.ScheduleRunID(run.ID),
		RunStatus: assistantwire.NotificationRunStatus(run.Status),
		Ack:       ack,
	}
}

func (s *Service) listNotifications(w http.ResponseWriter, r *http.Request) {
	if !userOnly(w, r) {
		return
	}
	limit := defaultNotificationLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			apierr.Write(w, http.StatusBadRequest, errors.New("limit must be a positive integer"))
			return
		}
		limit = min(n, maxNotificationRecords)
	}

	ctx := r.Context()
	s.notifs.mu.Lock()
	if err := s.loadNotificationsLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	recorded := append([]assistantwire.NotificationRecord(nil), s.notifs.items...)
	ackedRuns := make(map[string]time.Time, len(s.notifs.ackedRuns))
	for k, v := range s.notifs.ackedRuns {
		ackedRuns[k] = v
	}
	s.notifs.mu.Unlock()

	// Merge recent scheduled runs that have no dedicated notification record yet (e.g., historical runs or
	// runs mirrored directly to a channel), skipping owner/condition skips, ended markers, and dashboard routines.
	var runEntries []assistantwire.NotificationRecord
	if sc, err := s.lockedSchedule(ctx); err == nil {
		pageTasks := make(map[string]bool)
		for _, t := range sc.tasks {
			if t.PageID != "" {
				pageTasks[t.ID] = true
			}
		}
		for i := len(sc.runs) - 1; i >= 0; i-- {
			run := sc.runs[i]
			if run.ID == "" || run.OwnerSkipped || run.ConditionSkipped || run.Ended || pageTasks[run.RefID] {
				continue
			}
			if run.SessionID == "" && run.Status != runFailed {
				continue
			}
			prevAt, nextAt := sessionRunBounds(sc.runs, run)
			if notificationCoversRun(recorded, run, prevAt, nextAt) {
				continue
			}
			runEntries = append(runEntries, runToNotification(run, ackedRuns))
		}
		sc.mu.Unlock()
	}

	out := make([]assistantwire.NotificationRecord, 0, len(recorded)+len(runEntries))
	out = append(out, recorded...)
	out = append(out, runEntries...)
	for i := range out {
		if out[i].ConversationTitle == "" && out[i].MachineID != "" && out[i].SessionID != "" {
			if c, ok := s.session(ctx, string(out[i].MachineID), string(out[i].SessionID)); ok && strings.TrimSpace(c.Title) != "" {
				out[i].ConversationTitle = clip(strings.TrimSpace(c.Title), maxNotificationTitleRunes)
			}
		}
	}
	slices.SortFunc(out, func(a, b assistantwire.NotificationRecord) int {
		if !a.At.Equal(b.At) {
			if a.At.After(b.At) {
				return -1
			}
			return 1
		}
		return strings.Compare(string(b.ID), string(a.ID))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	apierr.WriteJSON(w, assistantwire.NotificationsResponse{Notifications: out})
}

func (s *Service) ackNotification(w http.ResponseWriter, r *http.Request) {
	if !userOnly(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("notification id is required"))
		return
	}
	state := assistantwire.NotificationAckHandled
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1024))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			var in assistantwire.NotificationAckRequest
			if err := json.Unmarshal(raw, &in); err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			if in.State != "" {
				if !in.State.Valid() {
					apierr.Write(w, http.StatusBadRequest, errors.New("invalid notification ack state"))
					return
				}
				state = in.State
			}
		}
	}

	ctx := r.Context()
	now := time.Now().UTC()

	if runID, isRun := strings.CutPrefix(id, runNotificationPrefix); isRun {
		if runID == "" {
			apierr.Write(w, http.StatusNotFound, errors.New("notification not found"))
			return
		}
		var foundRun ScheduleRun
		found := false
		if sc, err := s.lockedSchedule(ctx); err == nil {
			for i := len(sc.runs) - 1; i >= 0; i-- {
				if sc.runs[i].ID == runID {
					foundRun = sc.runs[i]
					found = true
					break
				}
			}
			sc.mu.Unlock()
		}
		if !found {
			apierr.Write(w, http.StatusNotFound, errors.New("notification not found"))
			return
		}
		s.notifs.mu.Lock()
		if err := s.loadNotificationsLocked(ctx); err != nil {
			s.notifs.mu.Unlock()
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if s.notifs.ackedRuns == nil {
			s.notifs.ackedRuns = map[string]time.Time{}
		}
		prevAt, hadPrev := s.notifs.ackedRuns[runID]
		if state == assistantwire.NotificationAckHandled {
			s.notifs.ackedRuns[runID] = now
		} else {
			delete(s.notifs.ackedRuns, runID)
		}
		if err := s.saveNotificationsLocked(ctx, now); err != nil {
			if hadPrev {
				s.notifs.ackedRuns[runID] = prevAt
			} else {
				delete(s.notifs.ackedRuns, runID)
			}
			s.notifs.mu.Unlock()
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		rec := runToNotification(foundRun, s.notifs.ackedRuns)
		s.notifs.mu.Unlock()
		s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
		apierr.WriteJSON(w, assistantwire.NotificationAckResponse{Notification: rec})
		return
	}

	s.notifs.mu.Lock()
	if err := s.loadNotificationsLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	targetID := assistantwire.NotificationID(id)
	idx := slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.ID == targetID })
	if idx < 0 {
		s.notifs.mu.Unlock()
		apierr.Write(w, http.StatusNotFound, errors.New("notification not found"))
		return
	}
	prevAck := s.notifs.items[idx].Ack
	if state == assistantwire.NotificationAckHandled {
		s.notifs.items[idx].Ack = assistantwire.HandledNotificationAck(now)
	} else {
		s.notifs.items[idx].Ack = assistantwire.UnhandledNotificationAck()
	}
	rec := s.notifs.items[idx]
	if err := s.saveNotificationsLocked(ctx, now); err != nil {
		s.notifs.items[idx].Ack = prevAck
		s.notifs.mu.Unlock()
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	s.notifs.mu.Unlock()
	s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
	apierr.WriteJSON(w, assistantwire.NotificationAckResponse{Notification: rec})
}

func (s *Service) claimExternalReceipt(ctx context.Context, id string) bool {
	book := &s.notifs
	book.mu.Lock()
	defer book.mu.Unlock()
	if id == "" || book.claims[id] || s.loadNotificationsLocked(ctx) != nil {
		return false
	}
	if slices.ContainsFunc(book.items, func(rec assistantwire.NotificationRecord) bool { return string(rec.ID) == id }) {
		return false
	}
	if book.claims == nil {
		book.claims = make(map[string]bool)
	}
	book.claims[id] = true
	return true
}

func (s *Service) maybeExternalReceipt(ctx context.Context, machine, session string, turnStart time.Time, running, attentionSuppressed bool) {
	if running {
		return
	}
	st, ok := s.store().(outboundreceipt.Store)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	records, err := st.Interactions(ctx, machine, session, 100)
	if err != nil {
		return
	}
	ids := outboundreceipt.InteractionIDs(records)
	if len(ids) == 0 {
		return
	}
	sends, err := st.SentAsUsersForInteractions(ctx, ids, time.Now().Add(-outboundreceipt.ReceiptLookback))
	if err != nil {
		return
	}
	var continued map[string]bool
	if outboundreceipt.HasBefore(records, s.born) {
		var page struct {
			Items []proto.Item `json:"items"`
		}
		if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": session, "turns": 4}, &page); err == nil {
			continued = outboundreceipt.ContinuationIDs(page.Items, turnStart)
		}
	}
	receipts := outboundreceipt.SelectAll(records, sends, s.born, turnStart, continued, func(id string) bool {
		return s.claimExternalReceipt(ctx, id)
	})
	if len(receipts) == 0 {
		return
	}
	space, _ := s.selfSpace(ctx, session)
	for _, receipt := range receipts {
		title, body := outboundreceipt.Text(s.botLang(ctx), receipt.Code, receipt.Title, receipt.Body)
		if s.exitPolicy(ctx, title+"\n"+body, session, space).Redact {
			title, body = s.redactedNotice(ctx, s.lang(ctx), space)
		}
		level := outboundreceipt.Level(receipt.Code, attentionSuppressed)
		id := string(receipt.ID)
		res, err := s.pushResult(withCard(ctx, cardNotifyUser), Notification{ID: id, Subtitle: "Persona", DeviceID: machine,
			SessionID: session, Title: title, Body: body, Level: level, RelatedKey: id, Track: space})
		if err != nil {
			s.logf("assistant: external receipt push failed: %v", err)
		} else if !attentionSuppressed && !res.Held {
			s.channelsCopied(machine, session, title, body)
		}
		saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		s.recordNotification(saveCtx, notificationEntry{id: id, kind: assistantwire.NotificationKindNotifyUser, source: cardNotifyUser,
			title: title, body: body, machineID: machine, sessionID: session, space: space, held: res.Held, heldReason: res.Reason})
		stop()
	}
}
