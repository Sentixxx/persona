package node

import (
	"io"
	"sync"
	"time"
)

// runnerStreams carries a hosted CLI's stdout and stderr from the runner's event reader to the node's line readers
// (readAssistant, watchAssistantStderr) and knows how far they applied the runner's sequence. Each output event is
// handed over whole and the writer waits until its reader has taken it, as io.Pipe does. An event counts as applied
// only once its reader comes back for more: a line reader asks again only after it handled every complete line it
// holds, so the event's line has been acted on. The applied cursor is what a node that hands the runner to the next
// process records: the next one re-dials with it and the runner replays exactly the later events (noderunner.Adopt).
// Both streams share one lock, so the cursor is never ahead of an event still being handled on the other stream.
type runnerStreams struct {
	mu   sync.Mutex
	cond *sync.Cond
	// put: the sequence of the last event handed to a reader (or the cursor the runner was adopted at).
	put    uint64
	s      [2]runnerStream
	closed bool // the event reader ended: readers get EOF once they took what was handed to them
	halted bool // handed over to the next node process: nothing more is handed over, nothing waits
}

type runnerStream struct {
	data    []byte
	pending uint64 // the event this stream's reader holds and has not come back from (0: none)
	rclosed bool
}

const (
	runnerStdout = 0
	runnerStderr = 1
)

func newRunnerStreams(base uint64) *runnerStreams {
	s := &runnerStreams{put: base}
	s.cond = sync.NewCond(&s.mu)
	return s
}

// reader is stream i's reading end.
func (s *runnerStreams) reader(i int) io.ReadCloser { return &runnerStreamReader{s: s, i: i} }

// hand gives event seq's bytes to stream i's reader and returns once the reader took all of them. It first waits for
// the reader to come back from the stream's previous event, so that event is applied before another is handed over.
func (s *runnerStreams) hand(i int, seq uint64, b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &s.s[i]
	for st.pending != 0 && !st.rclosed && !s.closed && !s.halted {
		s.cond.Wait()
	}
	if st.rclosed || s.closed || s.halted {
		return io.ErrClosedPipe
	}
	st.data, st.pending, s.put = b, seq, seq
	s.cond.Broadcast()
	for len(st.data) > 0 && !st.rclosed && !s.closed && !s.halted {
		s.cond.Wait()
	}
	if len(st.data) > 0 {
		return io.ErrClosedPipe
	}
	return nil
}

// closeWrite ends both streams: their readers read what they were handed, then EOF.
func (s *runnerStreams) closeWrite() {
	s.mu.Lock()
	s.closed = true
	s.cond.Broadcast()
	s.mu.Unlock()
}

// settle waits until each reader came back from what it was handed, or until the deadline.
func (s *runnerStreams) settle(deadline time.Time) {
	stop := time.AfterFunc(time.Until(deadline), func() {
		s.mu.Lock()
		s.cond.Broadcast()
		s.mu.Unlock()
	})
	defer stop.Stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	for (s.s[0].pending != 0 && !s.s[0].rclosed || s.s[1].pending != 0 && !s.s[1].rclosed) && time.Now().Before(deadline) {
		s.cond.Wait()
	}
}

// halt stops every handing over for good (the runner went to the next node process) and wakes what waits.
func (s *runnerStreams) halt() {
	s.mu.Lock()
	s.halted = true
	s.cond.Broadcast()
	s.mu.Unlock()
}

// cursor is the last sequence every event up to which was applied: the last one handed over, less any event a reader
// has not come back from.
func (s *runnerStreams) cursor() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.put
	for _, st := range s.s {
		if st.pending != 0 && st.pending-1 < c {
			c = st.pending - 1
		}
	}
	return c
}

type runnerStreamReader struct {
	s *runnerStreams
	i int
}

func (r *runnerStreamReader) Read(b []byte) (int, error) {
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &s.s[r.i]
	if len(st.data) == 0 && st.pending != 0 {
		st.pending = 0 // back for more: everything it was handed is applied
		s.cond.Broadcast()
	}
	for len(st.data) == 0 && !s.closed && !st.rclosed {
		s.cond.Wait()
	}
	if st.rclosed {
		return 0, io.ErrClosedPipe
	}
	if len(st.data) == 0 {
		return 0, io.EOF
	}
	n := copy(b, st.data)
	st.data = st.data[n:]
	if len(st.data) == 0 {
		s.cond.Broadcast()
	}
	return n, nil
}

func (r *runnerStreamReader) Close() error {
	s := r.s
	s.mu.Lock()
	s.s[r.i].rclosed = true
	s.cond.Broadcast()
	s.mu.Unlock()
	return nil
}
