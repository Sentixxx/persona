package scheduledrun

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type fakeTurnHost struct {
	mu             sync.Mutex
	session        proto.Session
	items          []proto.Item
	transient      bool
	lastUnreadable bool
}

func (h *fakeTurnHost) LastItem(context.Context, string, string) (proto.Item, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lastUnreadable {
		return proto.Item{}, false
	}
	if len(h.items) == 0 {
		return proto.Item{}, true
	}
	return h.items[len(h.items)-1], true
}

func (h *fakeTurnHost) Session(context.Context, string, string) (proto.Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.session, true
}

func (h *fakeTurnHost) MidTurnTail(context.Context, string, string) ([]proto.Item, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]proto.Item(nil), h.items...), true
}

func (h *fakeTurnHost) TransientRetryPending(context.Context, string, string, proto.Session) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.transient
}

func (h *fakeTurnHost) set(session proto.Session, transient bool, items ...proto.Item) {
	h.mu.Lock()
	h.session, h.transient, h.items = session, transient, items
	h.mu.Unlock()
}

func (h *fakeTurnHost) setLastUnreadable(unreadable bool) {
	h.mu.Lock()
	h.lastUnreadable = unreadable
	h.mu.Unlock()
}

func TestTransientRecoveryHoldsUntilFinalAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &fakeTurnHost{}
		working := proto.Session{SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true,
			TurnError: "API Error: 503", TurnErrorKind: proto.TurnErrorTransient}
		host.set(working, true, proto.Item{ID: "error", Role: "assistant", Kind: proto.KindText, Text: "API Error: 503"})
		watcher := NewTurnWatcher(host, time.Second)
		done := make(chan struct{})
		go func() {
			ended, ran := watcher.Wait(context.Background(), "server", "s1", nil)
			close(done)
			if !ended || !ran {
				t.Errorf("Wait = (%v, %v), want (true, true)", ended, ran)
			}
		}()
		synctest.Wait()
		<-time.After(4 * time.Second)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("transient recovery ended the watch early")
		default:
		}
		host.set(proto.Session{SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}, false,
			proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Recovered"})
		<-time.After(4 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("final answer did not end the watch")
		}
	})
}

func TestOfflineTransientSessionStillEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &fakeTurnHost{}
		host.set(proto.Session{SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true}, false,
			proto.Item{ID: "prompt", Role: "user", Kind: proto.KindText, Text: "Run"})
		watcher := NewTurnWatcher(host, time.Second)
		done := make(chan struct{})
		go func() {
			ended, ran := watcher.Wait(context.Background(), "server", "s1", nil)
			close(done)
			if !ended || !ran {
				t.Errorf("Wait = (%v, %v), want (true, true)", ended, ran)
			}
		}()
		synctest.Wait()
		<-time.After(2 * time.Second)
		host.set(proto.Session{SessionID: "s1", Status: proto.StatusOffline, State: proto.StateIdle, Assistant: true,
			TurnError: "503", TurnErrorKind: proto.TurnErrorTransient}, false,
			proto.Item{ID: "error", Role: "assistant", Kind: proto.KindText, Text: "503"})
		<-time.After(3 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("offline transient session held the watch")
		}
	})
}

func TestTransientNeedsYouBlipDoesNotEndWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &fakeTurnHost{}
		working := proto.Session{SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true}
		blocked := proto.Session{SessionID: "s1", Status: proto.StatusBlocked, State: proto.StateNeedsYou, Assistant: true}
		doneSess := proto.Session{SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}
		host.set(working, false, proto.Item{ID: "p1", Role: "user", Kind: proto.KindText, Text: "Run"})

		watcher := NewTurnWatcher(host, time.Second)
		done := make(chan struct{})
		var ended, ran bool
		go func() {
			ended, ran = watcher.Wait(context.Background(), "server", "s1", nil)
			close(done)
		}()
		synctest.Wait()
		<-time.After(time.Second)
		synctest.Wait()

		// A single-poll transient StatusBlocked / StateNeedsYou blip must not terminate the watch.
		host.set(blocked, false, proto.Item{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"})
		<-time.After(time.Second)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("single transient StateNeedsYou poll ended the watch early")
		default:
		}

		// Session resumes working before a second needs-you poll.
		host.set(working, false, proto.Item{ID: "tu2", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c2"})
		<-time.After(2 * time.Second)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("watch ended while session resumed working")
		default:
		}

		// Final completion ends the watch cleanly.
		host.set(doneSess, false, proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Finished."})
		<-time.After(3 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("final answer did not end the watch")
		}
		if !ended || !ran {
			t.Fatalf("Wait = (%v, %v), want (true, true)", ended, ran)
		}
	})
}

func TestSustainedUnconfirmedNeedsYouEndsAfterGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &fakeTurnHost{}
		host.set(proto.Session{SessionID: "s1", Status: proto.StatusBlocked, State: proto.StateNeedsYou, Assistant: true}, false,
			proto.Item{ID: "p1", Role: "user", Kind: proto.KindText, Text: "Run"})
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), UnconfirmedNeedsYouGrace+2*time.Second)
		defer cancel()
		ended, ran := NewTurnWatcher(host, time.Second).Wait(ctx, "server", "s1", nil)
		if elapsed := time.Since(start); elapsed != UnconfirmedNeedsYouGrace+time.Second {
			t.Fatalf("watch ended after %v, want the full grace after the first observation", elapsed)
		}
		if !ended || !ran {
			t.Fatalf("Wait = (%v, %v), want (true, true)", ended, ran)
		}
	})
}

func TestPendingInteractionNeedsYouEndsWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &fakeTurnHost{}
		host.set(proto.Session{SessionID: "s1", Status: proto.StatusBlocked, State: proto.StateNeedsYou, Assistant: true, PendingInteractions: 1}, false,
			proto.Item{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1"})
		ended, ran := waitForTurn(t, host)
		if !ended || !ran {
			t.Fatalf("Wait = (%v, %v), want (true, true)", ended, ran)
		}
	})
}

func TestToolResultMediaKeepsWatchOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &fakeTurnHost{}
		working := proto.Session{SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true}
		idle := proto.Session{SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}
		toolImg := proto.Item{ID: "640#media0", Role: "assistant", Kind: proto.KindImage, ToolUseID: "call_635_4"}
		host.set(working, false, proto.Item{ID: "p1", Role: "user", Kind: proto.KindText, Text: "Run"})

		watcher := NewTurnWatcher(host, time.Second)
		done := make(chan struct{})
		go func() {
			ended, ran := watcher.Wait(context.Background(), "server", "s1", nil)
			close(done)
			if !ended || !ran {
				t.Errorf("Wait = (%v, %v), want (true, true)", ended, ran)
			}
		}()
		synctest.Wait()
		<-time.After(time.Second)
		synctest.Wait()

		// Even if session status dips to done while the newest transcript item is a tool-result image,
		// the watch must stay open until the model answers.
		host.set(idle, false, toolImg)
		<-time.After(3 * time.Second)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("tool-result media ended the watch before the assistant replied")
		default:
		}

		host.set(idle, false, toolImg, proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Done."})
		<-time.After(3 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("final assistant reply did not end the watch")
		}
	})
}

func TestUnreadableNewestItemDoesNotCountAsIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &fakeTurnHost{}
		working := proto.Session{SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true}
		idle := proto.Session{SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}
		host.set(working, false, proto.Item{ID: "p1", Role: "user", Kind: proto.KindText, Text: "Run"})

		watcher := NewTurnWatcher(host, time.Second)
		done := make(chan struct{})
		var ended, ran bool
		go func() {
			ended, ran = watcher.Wait(context.Background(), "server", "s1", nil)
			close(done)
		}()
		synctest.Wait()
		<-time.After(time.Second)
		synctest.Wait()

		host.set(idle, false, proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Done."})
		host.setLastUnreadable(true)
		<-time.After(4 * time.Second)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("unreadable newest item was counted as an unchanged idle turn")
		default:
		}

		host.setLastUnreadable(false)
		<-time.After(3 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("readable unchanged idle turn did not end the watch")
		}
		if !ended || !ran {
			t.Fatalf("Wait = (%v, %v), want (true, true)", ended, ran)
		}
	})
}

func TestPersistentUnreadableItemsEndOnlyAtWatchDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &fakeTurnHost{}
		working := proto.Session{SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true}
		idle := proto.Session{SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}
		host.set(working, false, proto.Item{ID: "p1", Role: "user", Kind: proto.KindText, Text: "Run"})
		watcher := NewTurnWatcher(host, time.Second)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		done := make(chan struct{})
		var ended, ran bool
		go func() {
			ended, ran = watcher.Wait(ctx, "server", "s1", nil)
			close(done)
		}()
		synctest.Wait()
		<-time.After(2 * time.Second)
		host.set(idle, false, proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Done."})
		host.setLastUnreadable(true)
		<-time.After(7 * time.Second)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("watch ended before its deadline without a readable item")
		default:
		}
		<-time.After(2 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("watch did not end at its context deadline")
		}
		if ended || !ran {
			t.Fatalf("Wait = (%v, %v), want (false, true) at the watch deadline", ended, ran)
		}
	})
}

func TestNeedsYouFollowedByNewToolWorkStaysOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &fakeTurnHost{}
		working := proto.Session{SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true}
		blocked := proto.Session{SessionID: "s1", Status: proto.StatusBlocked, State: proto.StateNeedsYou, Assistant: true}
		idle := proto.Session{SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true}
		host.set(working, false, proto.Item{ID: "p1", Role: "user", Kind: proto.KindText, Text: "Run"})

		watcher := NewTurnWatcher(host, time.Second)
		done := make(chan struct{})
		var ended, ran bool
		go func() {
			ended, ran = watcher.Wait(context.Background(), "server", "s1", nil)
			close(done)
		}()
		synctest.Wait()
		<-time.After(time.Second)
		synctest.Wait()

		host.set(blocked, false, proto.Item{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1"})
		<-time.After(time.Second) // first NeedsYou poll records tu1
		synctest.Wait()
		host.set(blocked, false, proto.Item{ID: "tu2", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c2"})
		<-time.After(time.Second) // second NeedsYou poll sees new work instead of ending
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("new tool work after the first NeedsYou poll ended the watch")
		default:
		}

		host.set(idle, false, proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Finished."})
		<-time.After(3 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("final answer did not end the watch after work resumed")
		}
		if !ended || !ran {
			t.Fatalf("Wait = (%v, %v), want (true, true)", ended, ran)
		}
	})
}

func waitForTurn(t *testing.T, host *fakeTurnHost) (ended, ran bool) {
	t.Helper()
	watcher := NewTurnWatcher(host, time.Second)
	done := make(chan struct{})
	go func() {
		ended, ran = watcher.Wait(context.Background(), "server", "s1", nil)
		close(done)
	}()
	synctest.Wait()
	<-time.After(3 * time.Second)
	synctest.Wait()
	select {
	case <-done:
	default:
		t.Fatal("turn watcher did not finish")
	}
	return ended, ran
}
