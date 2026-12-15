package hub

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/webpush"
)

// pushWants is which devices' settings take a push.
type pushWants struct {
	Kind string        // "" every device | input | done
	Took time.Duration // done: how long the turn took
	Long time.Duration // done: what counts as a long one
}

func (w pushWants) fn() func(NotifyPrefs) bool {
	switch w.Kind {
	case "input":
		return func(p NotifyPrefs) bool { return p.Input }
	case "done":
		return func(p NotifyPrefs) bool { return p.wantsDone(w.Took, w.Long) }
	}
	return nil
}

// notifyDone delivers the same alert and preference decision through both channels. Only the center has apps and
// devices: a member's computers are the center's machines. owner is the manager that asked for it: the devices that
// turned its pushes off get none (NotifyPrefs.MutedManagers).
func (h *Hub) notifyDone(owner, kind, machineID, machine, sessionID, title, text string, wants pushWants) {
	h.notifyDoneUnder(owner, kind, machineID, machine, sessionID, title, text, wants, "", "", pushPolicy{level: levelFor(kind, ""), done: kind == assistantwire.NotifyDone})
}

// pushOutcome counts selected, reachable and buffered devices. A grading, attention or structured-dedup hold can
// create a held-push intercept. A mute or keyless cooldown records a drop without an intercept.
type pushOutcome struct {
	devices, reachable, kept int
	held                     string
	gradingBasis             string
}

func (o pushOutcome) reason() string {
	switch {
	case o.devices > 0:
		return ""
	case o.reachable > 0:
		return "filtered"
	}
	return "no_device"
}

// notifyDoneUnder marks the push with its collapse and recording IDs and tracks live and offline delivery.
func (h *Hub) notifyDoneUnder(owner, kind, machineID, machine, sessionID, title, text string, wants pushWants, collapseID, recordingID string, policy pushPolicy) pushOutcome {
	todoPushID := ""
	if policy.cardID == "" {
		if id, _, ok := assistantwire.TodoPushKeyParts(policy.relatedKey); ok {
			todoPushID = id
		}
	}
	build := func(l i18n.Lang) map[string]any {
		p := withInterruption(donePayloadIn(l, machineID, machine, sessionID, title, text), summaryInterruption(policy))
		if recordingID != "" {
			p["recording_id"] = recordingID
		}
		if policy.link != "" {
			p["link"] = policy.link // the page it opens (#19126); an app that does not know it opens what it did
		}
		if policy.cardID != "" {
			// Keep both keys for clients that withdraw by interaction ID.
			p["card_id"], p["interaction_id"] = policy.cardID, policy.cardID
		} else if todoPushID != "" {
			// Older clients must not withdraw a to-do just because it is absent from the interaction list.
			p["card_id"], p["todo_id"] = assistantwire.TodoAskCardID(todoPushID), todoPushID
		}
		return p
	}
	card := policy.cardID
	if card == "" && todoPushID != "" {
		card = assistantwire.TodoAskCardID(todoPushID)
	}
	if !h.sessionHiddenFromExtensions(machineID, sessionID) { // only of a session the extensions are shown (extension_private.go)
		h.emitToExtensions(owner, "agent.finished", map[string]any{"machine_id": machineID, "machine": machine, "session_id": sessionID, "title": title})
	}
	policy.manager, policy.title, policy.body = owner, title, text
	out := h.notifyAcrossTransports(owner, kind, build, policy, collapseID, card, wants)
	if policy.scheduledBriefing && out.held == "" {
		out.gradingBasis = assistantwire.GradingBasisScheduledBriefing
	}
	return out
}

func (h *Hub) notifyAcrossTransports(owner, kind string, build localized, policy pushPolicy, collapse, card string, wants pushWants) pushOutcome {
	var sent func(Device)
	if card != "" {
		sent = func(d Device) {
			if hasFeature(d, featureWithdraw) {
				h.push.ownerCardPushedTo(card, d.DeviceID)
			}
		}
	}
	fn, quiet := wants.fn(), wants.quiet()
	selected, reachable, held := h.push.sendFromPolicy(owner, policy, build, collapse, fn, quiet, nil, sent)
	return h.finishNotify(owner, kind, build, fn, quiet, selected, reachable, held)
}

func (h *Hub) finishNotify(owner, kind string, build localized, fn func(NotifyPrefs) bool, quiet quietRule, selected, reachable int, held string, features ...string) pushOutcome {
	var ws wsReach
	if held == "" {
		ws = h.notifyWSFrom(owner, kind, build, fn, quiet, features...)
	}
	return pushOutcome{devices: selected + ws.selected, reachable: reachable + ws.reachable, kept: ws.kept, held: held}
}

// managerPushCollapseID namespaces repeat notices by manager, independently of cards and other push kinds.
func managerPushCollapseID(manager, id string) string {
	if id == "" {
		return ""
	}
	manager = cmp.Or(manager, assistantwire.AssistantID)
	sum := sha256.New()
	sum.Write([]byte("push\x00"))
	sum.Write(binary.AppendUvarint(nil, uint64(len(manager))))
	sum.Write([]byte(manager))
	sum.Write([]byte(id))
	return "push:" + hex.EncodeToString(sum.Sum(nil)[:16])
}

func (h *Hub) notifyReply(owner, machineID, machine, sessionID, title, text string) {
	h.notifyReplyKeyed(owner, machineID, machine, sessionID, title, text, "")
}

func (h *Hub) notifyReplyKeyed(owner, machineID, machine, sessionID, title, text, key string) string {
	build := func(l i18n.Lang) map[string]any { return donePayloadIn(l, machineID, machine, sessionID, title, text) }
	wants := pushWants{Kind: "input"}
	policy := pushPolicy{kind: assistantwire.NotifyReply, level: assistantwire.LevelP0, relatedKey: replyKey(sessionID, text, key), title: title, body: text}
	return h.notifyAcrossTransports(owner, "reply", build, policy, "", "", wants).held
}

// replyKey deduplicates retries without suppressing a different question in the same session.
func replyKey(sessionID, text, given string) string {
	if given = strings.TrimSpace(given); given != "" {
		return given
	}
	sum := sha256.Sum256([]byte(sessionID + "\x00" + strings.TrimSpace(text)))
	return "reply:" + sessionID + ":" + hex.EncodeToString(sum[:8])
}

func (h *Hub) notifyDecide(owner, machineID, machine, sessionID, title, text string, todo assistantwire.NotifyTodo) {
	h.notifyDecideKeyed(owner, machineID, machine, sessionID, title, text, todo, "")
}

func (h *Hub) notifyDecideKeyed(owner, machineID, machine, sessionID, title, text string, todo assistantwire.NotifyTodo, relatedKey string) string {
	key := strings.TrimSpace(relatedKey)
	if _, id, _, ok := structuredPushKeyParts(key); !ok || id != todo.ID {
		// One key a round: the same decision does not ring twice in 12 hours, but a new round of it (asked again) does.
		key = "todo:" + todo.ID + "@" + todo.AskedAt.UTC().Format(time.RFC3339Nano)
	}
	todoReservation, ok := h.push.reserveTodoPush(key)
	if !ok {
		return interceptReasonDedup // the same to-do's decision rang and still waits on the owner
	}
	// To-do withdrawals use their own card ID so older apps keep them through interaction refreshes.
	card := ""
	if todo.ID != "" {
		card = assistantwire.TodoAskCardID(todo.ID)
	}
	build := func(i18n.Lang) map[string]any {
		p := decidePayloadIn(owner, machineID, machine, sessionID, title, text, todo)
		if card != "" {
			p["card_id"] = card
		}
		return p
	}
	wants := pushWants{Kind: "input"}
	sum := sha256.Sum256([]byte("todo_decide\x00" + todo.ID))
	policy := pushPolicy{kind: assistantwire.NotifyDecide, level: assistantwire.LevelP0, relatedKey: key, title: title, body: text}
	out := h.notifyAcrossTransports(owner, "assistant", build, policy, "td_"+hex.EncodeToString(sum[:12]), card, wants)
	h.push.settleTodoPush(todoReservation, out.held == "")
	return out.held
}

func (h *Hub) notifyInteraction(owner string, ix proto.Interaction, machine string, linkCovered bool) {
	h.notifyInteractionAt(owner, ix, machine, linkCovered, "", "")
}

func (h *Hub) notifyInteractionAt(owner string, ix proto.Interaction, machine string, linkCovered bool, level, key string) {
	h.notifyInteractionHinted(owner, ix, machine, linkCovered, level, key, "", "")
}

func (h *Hub) notifyInteractionHinted(owner string, ix proto.Interaction, machine string, linkCovered bool, level, key, depth, track string) pushOutcome {
	switch level {
	case assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2:
	default:
		level = assistantwire.LevelP0 // none, or one this hub does not know: a card interrupts
	}
	if key = strings.TrimSpace(key); key == "" {
		key = "ix:" + ix.ID
	}
	todoReservation, ok := h.push.reserveTodoPushCard(key, ix.ID)
	if !ok {
		return pushOutcome{held: interceptReasonDedup}
	}
	build := func(l i18n.Lang) map[string]any { return interactionPayloadAt(l, ix, machine, level) }
	summary := ix.Summary
	if ix.Private { // a Just me turn's card: what it asks stays in the app
		summary = ""
	}
	if !h.hiddenFromExtensions(ix) { // only of a card the extensions are shown (extension_private.go)
		h.emitToExtensions(owner, "agent.needs_you", map[string]any{"machine_id": ix.MachineID, "machine": machine, "session_id": ix.SessionID,
			"interaction_id": ix.ID, "kind": ix.Kind, "summary": summary})
	}
	wants := pushWants{Kind: "input"}
	fn, quiet := wants.fn(), wants.quiet()
	var only func(Device) bool
	var features []string
	if ix.Kind == proto.IxElicitation {
		only, features = takesElicitation, []string{"elicitation"}
	} else {
		fn = alertWanted(fn, linkCovered && h.linkDesktopOnline(owner))
	}
	policy := pushPolicy{kind: assistantwire.NotifyInput, level: level, relatedKey: key, title: summary, depth: depth, track: track}
	selected, reachable, held := h.push.sendCard(owner, policy, build, ix.ID, fn, quiet, only)
	out := h.finishNotify(owner, "interaction", build, fn, quiet, selected, reachable, held, features...)
	h.push.settleTodoPush(todoReservation, out.held == "")
	return out
}

// notifyWSFrom applies per-device preferences to sockets, offline rings and Web Push.
func (h *Hub) notifyWSFrom(manager, kind string, build localized, wants func(NotifyPrefs) bool, rule quietRule, required ...string) wsReach {
	msgs := map[i18n.Lang]map[string]any{}
	msgIn := func(l i18n.Lang) map[string]any {
		if m, ok := msgs[l]; ok {
			return m
		}
		m := notifyMessage(kind, build(l))
		msgs[l] = m
		return m
	}
	type form struct {
		lang  i18n.Lang
		quiet bool
	}
	encoded := map[form][]byte{}
	msgFor := func(l i18n.Lang, quiet bool) []byte {
		if b, ok := encoded[form{l, quiet}]; ok {
			return b
		}
		msg := msgIn(l)
		if quiet {
			msg = maps.Clone(msg)
			msg["quiet"] = true
		}
		b, _ := json.Marshal(msg)
		encoded[form{l, quiet}] = b
		return b
	}
	// Read desktop state before acquiring the socket registry lock.
	wants = alertWanted(wants, h.desktopOnline())
	// Read before h.mu as well: the user's time zone asks the assistant's profile.
	now, loc := time.Now(), (*time.Location)(nil)
	if rule != quietNone && h.push != nil {
		now, loc = h.push.now(), h.userLocation()
	}
	hushAll := rule == quietHushAll || h.push.attentionHushes() // the stricter of quiet mode and quiet hours
	wantsOn := func(device string) (ok, quiet bool) {
		prefs := defaultPrefs()
		if h.push != nil {
			prefs = h.push.prefs(device)
		}
		if prefs.mutes(manager) || wants != nil && !wants(prefs) {
			return false, false
		}
		quiet = rule != quietNone && prefs.Quiet.activeAt(now, loc)
		return !(quiet && rule == quietSkip), quiet || hushAll
	}
	var reach wsReach
	web := h.push.webPusher()
	h.mu.Lock()
	defer h.mu.Unlock()
	live := map[string]bool{} // devices whose ws_notify socket accepted this event
	for c := range h.clients {
		if c.role == roleReadOnly || c.role == roleScoped || !c.has("ws_notify") {
			continue
		}
		if len(required) > 0 && !c.has(required[0]) {
			continue
		}
		reach.reachable++
		ok, quiet := wantsOn(c.device)
		if !ok {
			continue
		}
		if b := msgFor(c.lang(), quiet); b != nil && c.queue(b) {
			live[c.device] = true
		}
		reach.selected++
		reach.liveDelivered = true
	}
	r := &h.rings
	at := r.clock()
	var routed map[string]bool
	for device, d := range r.devices {
		if live[device] || len(required) > 0 && !d.features[required[0]] {
			continue
		}
		if p := h.push; p != nil && routed == nil {
			routed = make(map[string]bool)
			p.mu.Lock()
			for _, route := range p.devices {
				if p.reachable(route) {
					routed[route.DeviceID], routed[route.CredentialID] = true, true
				}
			}
			p.mu.Unlock()
		}
		if device != "" && routed[device] {
			continue
		}
		ok, quiet := wantsOn(device)
		if !ok {
			continue
		}
		msg := msgFor(d.lang, quiet)
		if msg == nil {
			continue
		}
		payload := msgIn(d.lang)
		card, _ := payload["interaction_id"].(string)
		occurrence, _ := payload["interaction_created_at"].(string)
		d.add(ringedNotify{at: at, card: card, occurrence: occurrence, msg: msg, required: notifyRequirement(required)})
		reach.kept++
	}
	browsers := web.list()
	var open map[string]bool
	if len(browsers) != 0 {
		open = h.openWebDevicesLocked()
	}
	reach.liveDelivered = len(live) != 0
	for _, s := range browsers {
		if open[s.Device] || s.Credential != "" && open[credentialKey(s.Credential)] || !webSubHasFeatures(s.Features, required) {
			continue
		}
		reach.reachable++
		ok, quiet := wantsOn(s.Device)
		if !ok {
			continue
		}
		msg := webPushMessage(kind, msgIn(webPushLang(s, h.userLang)), quiet)
		plain, err := fitWebPush(msg)
		if err != nil {
			h.logf("web push %s: %v", cmp.Or(s.Browser, s.Device), err)
			continue
		}
		if !web.dispatchCurrent(s, plain, webpush.Message{TTL: webPushTTL, Urgency: webPushUrgency(kind), Topic: webpush.TopicFor(webPushTag(msg))}) {
			continue
		}
		reach.selected++
		reach.liveDelivered = true
	}
	return reach
}

// Retirement and replacement publish under mu. Reserve the subscription's FIFO
// position before either can invalidate this notification decision.
func (w *webPusher) dispatchCurrent(s webSub, plain []byte, msg webpush.Message) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.currentLocked(s) {
		return false
	}
	w.dispatch(s, plain, msg)
	return true
}

type wsReach struct {
	selected, reachable, kept int
	liveDelivered             bool
}

func notifyMessage(kind string, payload map[string]any) map[string]any {
	payload = cleanAlert(payload)
	aps, _ := payload["aps"].(map[string]any)
	alert, _ := aps["alert"].(map[string]any)
	msg := map[string]any{
		"type": "notify", "kind": kind,
		"machine_id": payload["machine_id"], "session_id": payload["session_id"],
		"title": alert["title"], "subtitle": alert["subtitle"], "body": alert["body"],
	}
	for _, key := range [...]string{"interaction_id", "interaction_created_at", "id", "extension_notification", "todo", "todo_id", "health", "recording_id", "link", "route", "share_id", "target_kind"} {
		if value, ok := payload[key]; ok {
			msg[key] = value
		}
	}
	return msg
}

// notifyWSForCredentials delivers a security notification across live WebSocket
// clients, offline notify rings, and Web Push strictly to enrolled credentials in allowed.
func (h *Hub) notifyWSForCredentials(kind string, build localized, allowed map[string]bool) wsReach {
	if len(allowed) == 0 {
		return wsReach{}
	}
	msgs := map[i18n.Lang]map[string]any{}
	msgIn := func(l i18n.Lang) map[string]any {
		if m, ok := msgs[l]; ok {
			return m
		}
		m := notifyMessage(kind, build(l))
		msgs[l] = m
		return m
	}
	encoded := map[i18n.Lang][]byte{}
	msgFor := func(l i18n.Lang) []byte {
		if b, ok := encoded[l]; ok {
			return b
		}
		b, _ := json.Marshal(msgIn(l))
		encoded[l] = b
		return b
	}
	var reach wsReach
	var web *webPusher
	if h.push != nil {
		web = h.push.webPusher()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	live := map[string]bool{}
	for c := range h.clients {
		if c.role != roleFull || !c.has("ws_notify") || !allowed[c.device] {
			continue
		}
		reach.reachable++
		if b := msgFor(c.lang()); b != nil && c.queue(b) {
			live[c.device] = true
		}
		reach.selected++
	}
	for device, ring := range h.rings.devices {
		if !allowed[device] || live[device] {
			continue
		}
		if msg := msgFor(ring.lang); msg != nil {
			ring.add(ringedNotify{at: h.rings.clock(), msg: msg})
			reach.kept++
		}
	}
	if web == nil {
		reach.liveDelivered = len(live) != 0
		return reach
	}
	browsers := web.list()
	var open map[string]bool
	if len(browsers) != 0 {
		open = h.openWebDevicesLocked()
	}
	reach.liveDelivered = len(live) != 0
	for _, s := range browsers {
		if s.Credential == "" || !allowed[s.Credential] {
			continue
		}
		if open[s.Device] || open[credentialKey(s.Credential)] {
			continue
		}
		reach.reachable++
		msg := webPushMessage(kind, msgIn(webPushLang(s, h.userLang)), false)
		plain, err := fitWebPush(msg)
		if err != nil {
			h.logf("web push %s: %v", cmp.Or(s.Browser, s.Device), err)
			continue
		}
		if !web.dispatchCurrent(s, plain, webpush.Message{TTL: webPushTTL, Urgency: webPushUrgency(kind), Topic: webpush.TopicFor(webPushTag(msg))}) {
			continue
		}
		reach.selected++
		reach.liveDelivered = true
	}
	return reach
}
