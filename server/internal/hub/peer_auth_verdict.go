package hub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

const (
	hdrPeerAuth     = "X-Persona-Peer-Auth"
	peerAuthRefused = "refused"
)

type peerAuthVerdict struct {
	mu  sync.Mutex
	raw string
}

type peerAuthVerdictKey struct{}

type wirePeerAuth struct {
	Role string `json:"r"`
	Exp  int64  `json:"exp,omitempty"`
}

func notePeerAuth(ctx context.Context, p principal) {
	verdict, ok := ctx.Value(peerAuthVerdictKey{}).(*peerAuthVerdict)
	if !ok {
		return
	}
	wire := wirePeerAuth{Role: p.Role}
	if !p.ExpiresAt.IsZero() {
		wire.Exp = p.ExpiresAt.UnixNano()
	}
	data, err := json.Marshal(wire)
	if err != nil {
		return
	}
	verdict.mu.Lock()
	defer verdict.mu.Unlock()
	if verdict.raw != peerAuthRefused {
		verdict.raw = base64.RawURLEncoding.EncodeToString(data)
	}
}

func notePeerAuthRefused(ctx context.Context) {
	if verdict, ok := ctx.Value(peerAuthVerdictKey{}).(*peerAuthVerdict); ok {
		verdict.mu.Lock()
		verdict.raw = peerAuthRefused
		verdict.mu.Unlock()
	}
}

func decodePeerAuth(raw string) (principal, bool) {
	data, err := base64.RawURLEncoding.DecodeString(raw)
	var wire wirePeerAuth
	if err != nil || json.Unmarshal(data, &wire) != nil || wire.Role == "" {
		return principal{}, false
	}
	p := principal{Role: wire.Role}
	if wire.Exp > 0 {
		p.ExpiresAt = time.Unix(0, wire.Exp)
	}
	return p, true
}

type peerAuthWriter struct {
	http.ResponseWriter
	verdict *peerAuthVerdict
	sent    bool
}

func (w *peerAuthWriter) stamp(final bool) {
	if w.sent {
		return
	}
	w.Header().Del(hdrPeerAuth)
	if !final {
		return
	}
	w.verdict.mu.Lock()
	defer w.verdict.mu.Unlock()
	if w.verdict.raw != "" {
		w.Header().Set(hdrPeerAuth, w.verdict.raw)
	}
	w.sent = true
}

func (w *peerAuthWriter) WriteHeader(code int) {
	w.stamp(code >= http.StatusOK || code == http.StatusSwitchingProtocols)
	w.ResponseWriter.WriteHeader(code)
}

func (w *peerAuthWriter) Write(data []byte) (int, error) {
	w.stamp(true)
	return w.ResponseWriter.Write(data)
}

func (w *peerAuthWriter) Flush() {
	w.stamp(true)
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *peerAuthWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
