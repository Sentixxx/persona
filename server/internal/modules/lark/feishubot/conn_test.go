package feishubot

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/botcard"
)

// newTestConn returns a connection with a controllable clock and no network.
func newTestConn() (*Conn, *time.Time) {
	c := NewConn(nil, nil, nil)
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	return c, &now
}

func partsLen(c *Conn) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.parts)
}

func TestCombineAssemblesPartsInTime(t *testing.T) {
	c, now := newTestConn()
	if got := c.combine(t.Context(), "m", 2, 0, []byte("a")); got != nil {
		t.Fatalf("the first part assembled a message early: %q", got)
	}
	*now = now.Add(time.Second)
	if got := c.combine(t.Context(), "m", 2, 1, []byte("b")); string(got) != "ab" {
		t.Fatalf("got %q, want ab", got)
	}
	if partsLen(c) != 0 {
		t.Fatal("a completed message stays in the parts map")
	}
}

// A slow link can deliver the parts more than partsLifetime apart; each arriving part proves the
// sender is still sending this message, so it must still assemble.
func TestCombineAssemblesPartsAfterSlowLinkGap(t *testing.T) {
	c, now := newTestConn()
	if got := c.combine(t.Context(), "m", 2, 0, []byte("a")); got != nil {
		t.Fatalf("first part = %q, want nil", got)
	}
	*now = now.Add(partsLifetime + time.Second)
	if got := c.combine(t.Context(), "m", 2, 1, []byte("b")); string(got) != "ab" {
		t.Fatalf("parts arriving %s apart assembled to %q, want ab", partsLifetime+time.Second, got)
	}
}

// Parts of one message keep arriving just under the lifetime apart; an unrelated split frame must
// not sweep the message, because a part of it arrived recently.
func TestCombineKeepsPartialAliveWhilePartsKeepArriving(t *testing.T) {
	c, now := newTestConn()
	c.combine(t.Context(), "m", 3, 0, []byte("a"))
	*now = now.Add(8 * time.Second)
	c.combine(t.Context(), "m", 3, 1, []byte("b"))
	*now = now.Add(8 * time.Second)
	c.combine(t.Context(), "n", 2, 0, []byte("x")) // triggers the expiry sweep inside combine
	*now = now.Add(8 * time.Second)
	if got := c.combine(t.Context(), "m", 3, 2, []byte("c")); string(got) != "abc" {
		t.Fatalf("got %q, want abc", got)
	}
}

func TestCombineRejectsBadSeq(t *testing.T) {
	c, _ := newTestConn()
	if got := c.combine(t.Context(), "m", 2, -1, []byte("a")); got != nil {
		t.Fatalf("seq -1 returned %q", got)
	}
	if got := c.combine(t.Context(), "m", 2, 2, []byte("a")); got != nil {
		t.Fatalf("seq 2 returned %q", got)
	}
	if partsLen(c) != 0 {
		t.Fatalf("a bad seq left %d partial(s) behind", partsLen(c))
	}
}

// The rest of a split message never arrives: once it is older than partsLifetime the periodic
// sweep reclaims it (each frame can be up to 16 MiB).
func TestAbandonedPartialIsReapedAfterTheLifetime(t *testing.T) {
	c, now := newTestConn()
	c.combine(t.Context(), "m", 2, 0, []byte("first half that never gets a second"))
	*now = now.Add(partsLifetime)
	c.sweepParts()
	if partsLen(c) != 1 {
		t.Fatalf("a partial exactly at the lifetime was swept")
	}
	*now = now.Add(time.Second)
	c.sweepParts()
	if partsLen(c) != 0 {
		t.Fatalf("an expired abandoned partial is still held: %d partial(s)", partsLen(c))
	}
}

func TestSweepPartsKeepsFreshPartials(t *testing.T) {
	c, now := newTestConn()
	c.combine(t.Context(), "old", 2, 0, []byte("a"))
	*now = now.Add(partsLifetime / 2)
	c.combine(t.Context(), "recent", 2, 0, []byte("x"))
	*now = now.Add(partsLifetime/2 + time.Second) // old is 11s old, recent is 6s old
	c.sweepParts()
	c.mu.Lock()
	_, old := c.parts["old"]
	_, recent := c.parts["recent"]
	c.mu.Unlock()
	if old || !recent {
		t.Fatalf("sweep kept old=%v recent=%v, want old=false recent=true", old, recent)
	}
}

func TestCardCallbackTransportProof(t *testing.T) {
	for _, tc := range []struct {
		name, domain string
		plainSocket  bool
		redirect     bool
		want         bool
	}{
		{name: "official Feishu", domain: DomainFeishu, want: true},
		{name: "official Lark", domain: DomainLark, want: true},
		{name: "custom TLS"},
		{name: "custom plaintext", plainSocket: true},
		{name: "official plaintext socket", domain: DomainFeishu, plainSocket: true},
		{name: "official endpoint redirected to custom TLS", domain: DomainFeishu, redirect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			mux := http.NewServeMux()
			var socketURL string
			var customEndpoint string
			mux.HandleFunc("POST /callback/ws/endpoint", func(w http.ResponseWriter, r *http.Request) {
				if tc.redirect && r.Host == strings.TrimPrefix(tc.domain, "https://") {
					http.Redirect(w, r, customEndpoint+r.URL.Path, http.StatusTemporaryRedirect)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"URL": socketURL}})
			})
			mux.HandleFunc("GET /socket", func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer ws.CloseNow()
				frame := Frame{Service: 9, Method: frameData, Headers: []Header{{"type", "card"}}, Payload: []byte("{}")}
				if err := ws.Write(ctx, websocket.MessageBinary, frame.Marshal()); err != nil {
					t.Error(err)
					return
				}
				for ctx.Err() == nil {
					if _, _, err := ws.Read(ctx); err != nil {
						return
					}
				}
			})
			tlsServer := httptest.NewTLSServer(mux)
			defer tlsServer.Close()
			customEndpoint = tlsServer.URL
			domain := tc.domain
			if domain == "" {
				domain = tlsServer.URL
			}
			socketURL = "wss" + strings.TrimPrefix(tlsServer.URL, "https") + "/socket"
			if tc.plainSocket {
				plain := httptest.NewServer(mux)
				defer plain.Close()
				socketURL = "ws" + strings.TrimPrefix(plain.URL, "http") + "/socket"
				if tc.domain == "" {
					domain = plain.URL
				}
			}
			client := tlsServer.Client()
			transport := client.Transport.(*http.Transport)
			transport.Proxy = nil
			// Route the official endpoint to the local certificate without disabling TLS verification.
			transport.TLSClientConfig.ServerName = "127.0.0.1"
			transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				if address == strings.TrimPrefix(tc.domain, "https://")+":443" {
					address = tlsServer.Listener.Addr().String()
				}
				return (&net.Dialer{}).DialContext(ctx, network, address)
			}
			got := make(chan bool, 1)
			conn := NewConn(New("cli_fixture", "secret", domain).WithHTTP(client), func(ctx context.Context, _ []byte) (any, error) {
				got <- botcard.FromOfficialConnection(ctx)
				return nil, nil
			}, t.Logf)
			old, stopOld := context.WithCancel(ctx)
			conn.combine(old, "card", 2, 0, []byte("old connection"))
			stopOld()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = conn.once(ctx)
			}()
			defer func() { cancel(); <-done }()
			select {
			case verified := <-got:
				if verified != tc.want {
					t.Fatalf("transport proof = %v, want %v", verified, tc.want)
				}
				if partsLen(conn) != 0 || conn.combine(old, "card", 2, 0, []byte("late part")) != nil || partsLen(conn) != 0 {
					t.Fatal("a partial from the old connection reached the current one")
				}
			case <-ctx.Done():
				t.Fatal("no callback reached the event handler")
			}
		})
	}
}

// End to end: the ping tick reaps a partial whose rest never arrives, without any new data frame.
func TestConnPingTickSweepsAbandonedParts(t *testing.T) {
	f := newFakeFeishu(t)
	conn := NewConn(New("cli_x", "secret", f.srv.URL),
		func(context.Context, []byte) (any, error) { return nil, nil }, t.Logf)
	var clockMu sync.Mutex
	base := time.Now()
	conn.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return base
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go conn.Run(ctx)
	ws := <-f.conns

	// One half of a split event; the other half is never sent.
	f.send(ws, &Frame{SeqID: 1, Service: 9, Method: frameData, Payload: []byte("first"),
		Headers: []Header{{"type", "event"}, {"message_id", "z"}, {"sum", "2"}, {"seq", "0"}}})
	waitFor(t, func() bool { return partsLen(conn) == 1 }, "the first part to be stored")

	// A ping tick that happens strictly AFTER the partial was stored spares it while the clock is
	// still frozen (not the immediate connect ping, which may race ahead of the data frame).
	pings := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.pings
	}
	pingsAtStore := pings()
	waitFor(t, func() bool { return pings() > pingsAtStore && partsLen(conn) == 1 },
		"a post-store ping to spare the fresh partial")

	// After the lifetime, a later ping tick reaps it even though no data frame arrived.
	clockMu.Lock()
	base = base.Add(partsLifetime + time.Second)
	clockMu.Unlock()
	waitFor(t, func() bool { return partsLen(conn) == 0 }, "the ping tick to reap the expired partial")
}

func waitFor(t *testing.T, ok func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
