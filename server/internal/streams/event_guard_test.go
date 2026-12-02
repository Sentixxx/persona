package streams

import (
	"bytes"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"
)

func TestEventAckIgnoresNonPositiveCounts(t *testing.T) {
	m := New(func(string, any) error { return nil })
	if err := m.Open("s1"); err != nil {
		t.Fatalf("Open: %v", err)
	}
	m.Event(EventAck, json.RawMessage(`{"id":"s1","n":-1000000}`))

	m.mu.Lock()
	s := m.streams["s1"]
	m.mu.Unlock()
	s.mu.Lock()
	inflight := s.inflight
	s.mu.Unlock()
	if inflight != 0 {
		t.Fatalf("inflight after negative EventAck = %d, want 0", inflight)
	}
}

func TestEventDataIgnoresEmptyFrames(t *testing.T) {
	m := New(func(string, any) error { return nil })
	if err := m.Open("s1"); err != nil {
		t.Fatalf("Open: %v", err)
	}
	m.Event(EventData, json.RawMessage(`{"id":"s1"}`))
	m.Event(EventData, json.RawMessage(`{"id":"s1","data":""}`))

	m.mu.Lock()
	s := m.streams["s1"]
	m.mu.Unlock()
	s.mu.Lock()
	qlen := len(s.queue)
	s.mu.Unlock()
	if qlen != 0 {
		t.Fatalf("queued slice count after empty EventData frames = %d, want 0", qlen)
	}
}

func TestEventWindowExceededDoesNotBlockCaller(t *testing.T) {
	unblock := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(unblock) }) }
	t.Cleanup(release)

	closedCh := make(chan dataMsg, 2)
	m := New(func(event string, params any) error {
		<-unblock
		if event == EventClose {
			if msg, ok := params.(dataMsg); ok {
				closedCh <- msg
			}
		}
		return nil
	})
	if err := m.Open("s1"); err != nil {
		t.Fatalf("Open: %v", err)
	}

	oversized, err := json.Marshal(dataMsg{ID: "s1", Data: make([]byte, window+1)})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	returned := make(chan struct{})
	go func() {
		m.Event(EventData, oversized)
		close(returned)
	}()

	select {
	case <-returned:
	case <-time.After(200 * time.Millisecond):
		release()
		<-returned
		t.Fatal("Mux.Event blocked on m.send when aborting window-exceeded stream")
	}

	small, _ := json.Marshal(dataMsg{ID: "s1", Data: []byte("x")})
	m.Event(EventData, small)

	release()
	select {
	case msg := <-closedCh:
		if msg.ID != "s1" || msg.Err == "" {
			t.Fatalf("EventClose = %+v, want s1 with non-empty error", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected async EventClose after releasing send")
	}
	waitFor(t, func() bool { return m.Len() == 0 }, "aborted stream removed from Mux")
}

func TestOpenRejectsEmptyID(t *testing.T) {
	m := New(func(string, any) error { return nil })
	if err := m.Open(""); err == nil {
		t.Fatal("Open(\"\") = nil, want non-nil error")
	}
	if m.Len() != 0 {
		t.Fatalf("Len() after rejected empty Open = %d, want 0", m.Len())
	}
}

type recordHalfConn struct {
	mu         sync.Mutex
	buf        bytes.Buffer
	wroteEOF   chan struct{}
	closed     chan struct{}
	eofOnce    sync.Once
	closeOnce  sync.Once
	readCalled bool
}

func newRecordHalfConn() *recordHalfConn {
	return &recordHalfConn{
		wroteEOF: make(chan struct{}),
		closed:   make(chan struct{}),
	}
}

func (c *recordHalfConn) Read([]byte) (int, error) {
	c.mu.Lock()
	c.readCalled = true
	c.mu.Unlock()
	<-c.closed
	return 0, io.EOF
}

func (c *recordHalfConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *recordHalfConn) CloseWrite() error {
	c.eofOnce.Do(func() { close(c.wroteEOF) })
	return nil
}

func (c *recordHalfConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return nil
}

func TestEventDataAfterEOFBeforeStartHalfCloseIsIgnored(t *testing.T) {
	m := New(func(string, any) error { return nil })
	if err := m.Open("s1"); err != nil {
		t.Fatalf("Open: %v", err)
	}
	mustRaw := func(msg dataMsg) json.RawMessage {
		b, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		return b
	}
	m.Event(EventData, mustRaw(dataMsg{ID: "s1", Data: []byte("before")}))
	m.Event(EventEOF, mustRaw(dataMsg{ID: "s1"}))
	m.Event(EventData, mustRaw(dataMsg{ID: "s1", Data: []byte("after")}))

	conn := newRecordHalfConn()
	t.Cleanup(func() { _ = conn.Close() })
	m.StartHalfClose("s1", conn, false)

	select {
	case <-conn.wroteEOF:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for CloseWrite")
	}
	conn.mu.Lock()
	got := conn.buf.String()
	conn.mu.Unlock()
	if got != "before" {
		t.Fatalf("written bytes = %q, want %q (post-EOF data queued before StartHalfClose)", got, "before")
	}
}

func TestEventAbortCloseDropsQueuedBytesAndRejectsStart(t *testing.T) {
	m := New(func(string, any) error { return nil })
	if err := m.Open("s1"); err != nil {
		t.Fatalf("Open: %v", err)
	}
	dataRaw, _ := json.Marshal(dataMsg{ID: "s1", Data: []byte("stale")})
	abortRaw, _ := json.Marshal(dataMsg{ID: "s1", Abort: true})

	m.Event(EventData, dataRaw)
	m.mu.Lock()
	s := m.streams["s1"]
	m.mu.Unlock()

	m.Event(EventClose, abortRaw)

	s.mu.Lock()
	aborted := s.aborted
	queued := s.queued
	qlen := len(s.queue)
	s.mu.Unlock()
	if !aborted || queued != 0 || qlen != 0 {
		t.Fatalf("after abort EventClose: aborted=%v queued=%d len(queue)=%d, want true, 0, 0", aborted, queued, qlen)
	}

	conn := newRecordHalfConn()
	m.Start("s1", conn)
	select {
	case <-conn.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Start on aborted stream did not close conn")
	}
	conn.mu.Lock()
	got := conn.buf.String()
	readCalled := conn.readCalled
	conn.mu.Unlock()
	if got != "" || readCalled {
		t.Fatalf("aborted stream pumped conn: wrote=%q readCalled=%v, want empty and false", got, readCalled)
	}
}
