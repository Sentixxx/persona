package node

import (
	"encoding/json"
	"slices"
	"testing"
)

type agyLiveDeltaFixture struct {
	n    *Node
	hub  *runtimeHub
	conn *runtimeConn
	id   string
}

func newAgyLiveDeltaFixture(t *testing.T) *agyLiveDeltaFixture {
	t.Helper()
	n, hub := runtimeNode(t)
	const conversation = "11111111-1111-4111-8111-111111111111"
	id := agyAgent + "-" + conversation
	host := dialRuntime(t, n, map[string]any{"runtime": "agy", "name": "Antigravity", "agent": "agy", "launcher": "agy",
		"caps": map[string]any{"send": true, "interrupt": true}})
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": id, "status": "working"}}})
	waitFor(t, "AGY runtime session listed", func() bool { return n.runtimes.ownerOf(id) != nil })
	return &agyLiveDeltaFixture{n: n, hub: hub, conn: n.runtimes.ownerOf(id), id: id}
}

func (f *agyLiveDeltaFixture) send(t *testing.T, text string) {
	t.Helper()
	params, err := json.Marshal(map[string]string{"session_id": f.id, "text": text})
	if err != nil {
		t.Fatal(err)
	}
	f.n.runtimeEvent(f.conn, "session.delta", params)
}

func (f *agyLiveDeltaFixture) texts() []string {
	f.hub.mu.Lock()
	defer f.hub.mu.Unlock()
	out := make([]string, 0, len(f.hub.deltas))
	for _, raw := range f.hub.deltas {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &p)
		out = append(out, p.Text)
	}
	return out
}

func TestAgyACPDeltaClearsPreviouslyWatchedText(t *testing.T) {
	f := newAgyLiveDeltaFixture(t)
	args := map[string]any{"session_id": f.id}
	if _, err := nodeCall(t, f.n, "session.watch", args); err != nil {
		t.Fatal(err)
	}
	f.send(t, "Checking")
	if _, err := nodeCall(t, f.n, "session.unwatch", args); err != nil {
		t.Fatal(err)
	}
	// The companion ends the text it started on the previous watch. The hub still
	// has the preview and could replay it to the next subscriber.
	f.send(t, "Unwatched text")
	f.send(t, "")
	if _, err := nodeCall(t, f.n, "session.watch", args); err != nil {
		t.Fatal(err)
	}
	f.send(t, "The report is ready.")
	waitFor(t, "newly watched reply", func() bool {
		texts := f.texts()
		return len(texts) > 0 && texts[len(texts)-1] == "The report is ready."
	})
	if got, want := f.texts(), []string{"Checking", "", "The report is ready."}; !slices.Equal(got, want) {
		t.Fatalf("delta texts = %q, want %q", got, want)
	}
}
