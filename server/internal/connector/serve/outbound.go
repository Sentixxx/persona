package serve

import (
	"errors"
	"maps"
	"sync"

	"github.com/nwverse/persona/server/internal/connector"
)

// outboundRuns shares one outbound.send by request key. Confirmed deliveries
// (sent / already_delivered) are remembered (bounded by doneMost) and replayed
// as already_delivered on subsequent retries; failures and unknown outcomes are
// shared only with concurrent waiters and forgotten afterward.
type outboundRuns struct {
	mu    sync.Mutex
	runs  map[string]*outboundRun
	order []string
}

type outboundRun struct {
	done     chan struct{}
	finished bool
	res      OutboundSendResult
	err      error
}

func (w *outboundRuns) do(key string, run func() (OutboundSendResult, error)) (OutboundSendResult, error) {
	w.mu.Lock()
	if prev, ok := w.runs[key]; ok {
		alreadyFinished := prev.finished
		w.mu.Unlock()
		<-prev.done
		res := cloneOutboundSendResult(prev.res)
		if alreadyFinished && res.Outcome == connector.OutboundOutcomeSent {
			res.Outcome = connector.OutboundOutcomeAlreadyDelivered
		}
		return res, prev.err
	}
	if w.runs == nil {
		w.runs = map[string]*outboundRun{}
	}
	cur := &outboundRun{done: make(chan struct{})}
	w.runs[key] = cur
	w.mu.Unlock()

	completed := false
	defer func() {
		if completed {
			return
		}
		cur.res = OutboundSendResult{Outcome: connector.OutboundOutcomeUnknown}
		cur.err = errors.New("outbound send panicked")
		w.mu.Lock()
		cur.finished = true
		delete(w.runs, key)
		w.mu.Unlock()
		close(cur.done)
	}()

	res, err := run()
	cur.res = cloneOutboundSendResult(res)
	cur.err = err

	w.mu.Lock()
	cur.finished = true
	if err == nil && (cur.res.Outcome == connector.OutboundOutcomeSent || cur.res.Outcome == connector.OutboundOutcomeAlreadyDelivered) {
		w.order = append(w.order, key)
		if len(w.order) > doneMost {
			delete(w.runs, w.order[0])
			w.order = w.order[1:]
		}
	} else {
		delete(w.runs, key)
	}
	w.mu.Unlock()
	completed = true
	close(cur.done)
	return cloneOutboundSendResult(cur.res), cur.err
}

func cloneOutboundSendResult(in OutboundSendResult) OutboundSendResult {
	out := in
	if len(in.Target) > 0 {
		out.Target = maps.Clone(in.Target)
	}
	return out
}
