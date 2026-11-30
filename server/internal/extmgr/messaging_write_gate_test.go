package extmgr

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Which requests are outward messaging writes: every write under a source or the old Lark API, never a read, never
// the list of sources, never another prefix; "//", "." and ".." do not take one past.
func TestMessagingOutwardWrite(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"POST", "/api/v1/messaging/lark/conversations/c/messages", true},
		{"POST", "/api/v1/messaging/lark/conversations/c/outbound", true},
		{"POST", "/api/v1/messaging/lark/conversations/c/attachments", true},
		{"POST", "/api/v1/messaging/lark/messages/m/reactions", true},
		{"POST", "/api/v1/messaging/lark/messages/m/actions/forward", true},
		{"POST", "/api/v1/messaging/lark/documents/comments/t/replies", true},
		{"PUT", "/api/v1/messaging/lark/anything", true},
		{"DELETE", "/api/v1/messaging/lark/messages/m", true},
		{"POST", "/api/v1/lark/messages/m/replies", true},
		{"POST", "/api/v1/lark", true},
		{"PATCH", "/api/v1/lark/calendar/events/e", true},
		{"POST", "/api/v1//lark/messages/m/replies", true},
		{"POST", "/api/v1/x/../lark/messages/m/replies", true},
		{"POST", "/api/v1/./messaging/lark/conversations/c/messages", true},
		{"GET", "/api/v1/messaging/lark/conversations/c/messages", false},
		{"GET", "/api/v1/messaging/lark/conversations/c/senders", false},
		{"HEAD", "/api/v1/lark/media/k", false},
		{"OPTIONS", "/api/v1/lark/messages/m/replies", false},
		{"POST", "/api/v1/messaging", false},
		{"POST", "/api/v1/larkx/send", false},
		{"POST", "/api/v1/examplefeed/rooms/r/send", false},
		{"POST", "/api/v1/sessions/m/s/messages", false},
	} {
		if got := messagingOutwardWrite(c.method, c.path); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.path, got, c.want)
		}
	}
}

// Who may make an outward messaging write at the manager, as the hub's headers say: the user's own signed-in device
// only. The hub's token (no device), an extension's token (any scopes), a pairing code and an answer-only device are
// refused; reads stay open to each of them.
func TestRefuseMessagingWrite(t *testing.T) {
	for _, c := range []struct {
		name    string
		p       principal
		refused bool
	}{
		{"the hub's token on loopback", principal{Role: roleFull, Owner: true}, true},
		{"the hub's token", principal{Role: roleFull}, true},
		{"an extension's token", principal{ID: "ext_1", Role: roleExtension, Extension: "example", Scopes: []string{"*"}}, true},
		{"an extension claiming the full role", principal{ID: "ext_1", Role: roleFull, Extension: "example"}, true},
		{"a pairing code", principal{ID: "pair_x", Role: roleFull, Paired: true}, true},
		{"an answer-only device", principal{ID: "watch", Role: roleAnswer}, true},
		{"a scoped device", principal{ID: "kiosk", Role: "scoped"}, true},
		{"the user's phone", principal{ID: "phone", Role: roleFull}, false},
	} {
		for _, method := range []string{"POST", "GET"} {
			for _, path := range []string{"/api/v1/messaging/lark/conversations/c/messages", "/api/v1/messaging/lark/conversations/c/outbound", "/api/v1/lark/messages/m/replies"} {
				r := httptest.NewRequest(method, path, strings.NewReader("{}"))
				r = r.WithContext(withPrincipal(r.Context(), c.p))
				w := httptest.NewRecorder()
				want := c.refused && method == "POST"
				if got := refuseMessagingWrite(w, r); got != want {
					t.Fatalf("%s %s %s: refused %v, want %v", c.name, method, path, got, want)
				}
				if want && (w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), codeMessagingWriteNeedsDevice)) {
					t.Fatalf("%s: %d %s", c.name, w.Code, w.Body.String())
				}
			}
		}
	}
	// A handler called with no principal at all (no hub headers) is not one of the user's devices either.
	r := httptest.NewRequest("POST", "/api/v1/messaging/lark/conversations/c/messages", nil)
	if !refuseMessagingWrite(httptest.NewRecorder(), r) {
		t.Fatal("a write with no principal went through")
	}
}

// The gate as the hub relays: a write that names an extension in the hub's headers never reaches the source, while
// the same write from the user's phone does (TestExtensionMessaging installs a real source; here it is enough that
// the gate answers before the source lookup's 404).
func TestRelayedMessagingWriteByExtensionRefused(t *testing.T) {
	h, _ := extensionTestHub(t)
	_ = h.routes() // sets the manager's API mux
	relayed := func(role, device, ext string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/messaging/nosuch/conversations/c/messages", strings.NewReader(`{"text":"hi"}`))
		r.Header.Set("X-Persona-Role", role)
		r.Header.Set("X-Persona-Device", device)
		if ext != "" {
			r.Header.Set("X-Persona-Extension", ext)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := relayed(roleExtension, "ext_1", "example"); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), codeMessagingWriteNeedsDevice) {
		t.Fatalf("an extension's relayed write: %d %s", w.Code, w.Body.String())
	}
	if w := relayed(roleFull, "", ""); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), codeMessagingWriteNeedsDevice) {
		t.Fatalf("the hub's token relayed: %d %s", w.Code, w.Body.String())
	}
	if w := relayed(roleFull, "phone", ""); w.Code != http.StatusNotFound {
		t.Fatalf("the user's phone passes the gate (and finds no such source): %d %s", w.Code, w.Body.String())
	}
}
