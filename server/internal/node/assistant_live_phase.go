package node

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A Persona conversation's wait before its first words, told to the apps as SessionLive.Phase (proto/live.go). The
// longest wait of a turn is often before anything is said: a process that starts, a model that reads the whole
// conversation again when its prompt cache is cold. Until now the apps only knew "processing" for all of it. The node
// knows each step as it happens, so it says it: only steps that happened, each once, in order, and never one the
// turn went back to.
//
//	cold turn:  starting (process spawned) -> loading (message written; the model reads it all)
//	            -> waiting (the model's answer began) -> thinking (first thinking delta) -> replying (first text)
//	warm turn:  waiting (message written) -> thinking -> replying
//
// Slow turns on once the turn waited livePhaseSlow without words; it is read on the watch's live tick (pumpLive), so a
// turn nobody watches costs nothing. Replying ends the wait: the tracker forgets the turn, and the next tick clears the
// line (live text takes over in the apps). A turn's end, its failure or a stop clears it as well.

// livePhaseSlow is how long a turn waits for its first words before the apps say it is slow (and not to send again).
// Warm turns usually answer within a few seconds; a cold one past this is worth a word.
const livePhaseSlow = 15 * time.Second

var livePhaseRank = map[string]int{
	proto.LivePhaseStarting: 1,
	proto.LivePhaseLoading:  2,
	proto.LivePhaseWaiting:  3,
	proto.LivePhaseThinking: 4,
	proto.LivePhaseReplying: 5,
}

type livePhaseTurn struct {
	phase   string
	began   time.Time
	cold    bool
	waiting int
	attempt int
	max     int
}

// livePhases is each Persona conversation's current wait, by session id. The zero value is ready.
type livePhases struct {
	mu    sync.Mutex
	turns map[string]*livePhaseTurn
	// sent records each phase a turn emitted, in order (tests and the demo log read it; capped per conversation).
	sent map[string][]string
}

// begin starts a turn's wait at phase (starting for a process that is being spawned, waiting for a warm one). A turn
// already under way keeps its phase: a message sent while one waits does not start the wait again.
func (l *livePhases) begin(id, phase string, cold bool, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.turns == nil {
		l.turns = map[string]*livePhaseTurn{}
	}
	if _, ok := l.turns[id]; ok {
		return false
	}
	l.turns[id] = &livePhaseTurn{phase: phase, began: now, cold: cold}
	l.record(id, phase)
	return true
}

// advance moves the turn to phase if that is later than where it is; false when nothing changed.
func (l *livePhases) advance(id, phase string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.turns[id]
	if t == nil || livePhaseRank[phase] <= livePhaseRank[t.phase] {
		return false
	}
	t.phase = phase
	l.record(id, phase)
	if phase == proto.LivePhaseReplying {
		delete(l.turns, id) // the words came: the wait is over
	}
	return true
}

func (l *livePhases) record(id, phase string) {
	if l.sent == nil {
		l.sent = map[string][]string{}
	}
	s := append(l.sent[id], phase)
	if len(s) > 32 {
		s = s[len(s)-32:]
	}
	l.sent[id] = s
}

// update changes a waiting turn's facts; false when there is no such turn.
func (l *livePhases) update(id string, f func(*livePhaseTurn)) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.turns[id]
	if t == nil {
		return false
	}
	f(t)
	return true
}

// end forgets the turn's wait; true when there was one.
func (l *livePhases) end(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.turns[id]
	delete(l.turns, id)
	return ok
}

func (l *livePhases) cold(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.turns[id] != nil && l.turns[id].cold
}

func (l *livePhases) waiting(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.turns[id] != nil
}

// live is the turn's wait as a status line at now; false when the conversation waits for nothing.
func (l *livePhases) live(id string, now time.Time) (*proto.SessionLive, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.turns[id]
	if t == nil {
		return nil, false
	}
	return livePhaseLine(t, now), true
}

// livePhaseLine is a waiting turn as the status line the apps read.
func livePhaseLine(t *livePhaseTurn, now time.Time) *proto.SessionLive {
	out := &proto.SessionLive{
		// whole seconds waited: it changes on the watch's tick, so the line goes out about once a second and the apps
		// never take a long wait for a line that went stale (web lib/live.ts LIVE_STALE_MS)
		ElapsedS:     int(now.Sub(t.began) / time.Second),
		Phase:        t.phase,
		Cold:         t.cold,
		Slow:         t.phase != proto.LivePhaseThinking && now.Sub(t.began) >= livePhaseSlow,
		RetryAttempt: t.attempt,
		RetryMax:     t.max,
		Thinking:     t.phase == proto.LivePhaseThinking,
		At:           now.UTC().Format(time.RFC3339),
	}
	if t.waiting > 0 {
		out.Facts = &proto.LiveFacts{WaitingOnOwner: t.waiting}
	}
	return out
}

func (l *livePhases) history(id string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.sent[id]...)
}

// pushLivePhase sends the conversation's wait now, to a client that watches it (nothing otherwise: the watch's first
// tick sends it when one opens the conversation).
func (n *Node) pushLivePhase(id string) {
	n.mu.Lock()
	w := n.watches[id]
	n.mu.Unlock()
	if w == nil {
		return
	}
	live, _ := n.livePhases.live(id, time.Now())
	n.setLive(w, live)
}

// livePhaseBegin: a Persona conversation's turn starts waiting; fresh is a process being spawned for it.
func (n *Node) livePhaseBegin(id string, fresh bool) {
	phase := proto.LivePhaseWaiting
	if fresh {
		phase = proto.LivePhaseStarting
	}
	if n.livePhases.begin(id, phase, fresh, time.Now()) {
		n.logf("live_phase session=%s phase=%s cold=%t", short(id), phase, fresh)
		n.pushLivePhase(id)
	}
}

// livePhaseFacts: the counts of the snapshot the message goes with.
func (n *Node) livePhaseFacts(id string, waitingOnOwner int) {
	if waitingOnOwner > 0 && n.livePhases.update(id, func(t *livePhaseTurn) { t.waiting = waitingOnOwner }) {
		n.pushLivePhase(id)
	}
}

// livePhaseAdvance moves the turn on to phase (assistant.go's send and stream reader).
func (n *Node) livePhaseAdvance(id, phase string) {
	if n.livePhases.advance(id, phase) {
		n.logf("live_phase session=%s phase=%s", short(id), phase)
		n.pushLivePhase(id)
	}
}

// livePhaseAnswerBegan: the model's answer began (message_start). A request that read nothing from the prompt cache
// and wrote some read the conversation from the start: cold, even in a process that was running.
func (n *Node) livePhaseAnswerBegan(id string, cacheRead, cacheCreate int) {
	if !n.livePhases.waiting(id) {
		return
	}
	if cacheRead == 0 && cacheCreate > 0 {
		n.livePhases.update(id, func(t *livePhaseTurn) { t.cold = true })
	}
	if n.livePhases.advance(id, proto.LivePhaseWaiting) {
		n.logf("live_phase session=%s phase=%s cold=%t cache_read=%d cache_write=%d", short(id), proto.LivePhaseWaiting,
			n.livePhases.cold(id), cacheRead, cacheCreate)
	}
	n.pushLivePhase(id) // cold may have changed
}

// livePhaseRetry: the model request failed and Claude tries again (system api_retry).
func (n *Node) livePhaseRetry(id string, attempt, max int) {
	if n.livePhases.update(id, func(t *livePhaseTurn) { t.attempt, t.max = attempt, max }) {
		n.pushLivePhase(id)
	}
}

// livePhaseEnd: the turn ended, failed or was stopped before its first words.
func (n *Node) livePhaseEnd(id string) {
	if n.livePhases.end(id) {
		n.pushLivePhase(id)
	}
}
