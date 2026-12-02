package transcript

import (
	"encoding/json"
	"testing"
)

// A Claude sender's envelope names its session (from-session): the item carries it, whichever way the message came in,
// so the apps can link a child's report to the child. An envelope without one, and Persona's own messages, carry none.
func TestPeerMessageFromSession(t *testing.T) {
	env := func(attrs, body string) string {
		return "Another Claude session sent a message:\n<cross-session-message " + attrs + ">\n" + body + "\n</cross-session-message>\n\nThis came from another Claude session — not typed by your user."
	}
	withSession := env(`from="uds:/tmp/w.sock" from-session="9f1c2d3e-aaaa-bbbb-cccc-0123456789ab" hop-chain="0123456789abcdef01234567" from-name="parser-worker" from-mode="bypass"`, "Parser done.")

	// typed into the session's input (a plain user line)
	line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u", "message": map[string]any{"role": "user", "content": withSession}})
	if it := only(t, ParseLine(1, line, &Meta{})); it.From != "parser-worker" || it.FromSession != "9f1c2d3e-aaaa-bbbb-cccc-0123456789ab" {
		t.Fatalf("typed line: %+v", it)
	}

	// to an idle session: a hidden line with a peer origin
	idle, _ := json.Marshal(map[string]any{"type": "user", "uuid": "p", "isMeta": true, "timestamp": "2026-11-06T14:54:49.365Z",
		"origin":  map[string]any{"kind": "peer", "from": "uds:/tmp/w.sock", "name": "parser-worker", "body": "Parser done."},
		"message": map[string]any{"role": "user", "content": withSession}})
	if it := only(t, ParseLine(2, idle, &Meta{TurnClosed: true})); it.FromSession != "9f1c2d3e-aaaa-bbbb-cccc-0123456789ab" {
		t.Fatalf("idle peer: %+v", it)
	}

	// absorbed mid-turn: a queued command attachment
	att, _ := json.Marshal(map[string]any{"type": "attachment", "uuid": "q", "attachment": map[string]any{
		"type": "queued_command", "commandMode": "prompt", "prompt": withSession,
		"origin": map[string]any{"kind": "peer", "name": "parser-worker", "body": "Parser done."}}})
	if it := only(t, ParseLine(3, att, &Meta{})); !it.Queued || it.FromSession != "9f1c2d3e-aaaa-bbbb-cccc-0123456789ab" {
		t.Fatalf("absorbed: %+v", it)
	}

	// no from-session (an older sender), and an id with characters the node never accepts
	for _, attrs := range []string{`from="uds:/x" from-name="ark-d1"`, `from-session="bad id" from-name="ark-d1"`} {
		line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "n", "message": map[string]any{"role": "user", "content": env(attrs, "hi")}})
		if it := only(t, ParseLine(4, line, &Meta{})); it.From != "ark-d1" || it.FromSession != "" {
			t.Fatalf("%s: %+v", attrs, it)
		}
	}

	// Persona's own messages through the inbox are the user's words, from no session
	persona, _ := json.Marshal(map[string]any{"type": "user", "uuid": "pp", "isMeta": true,
		"origin":  map[string]any{"kind": "peer", "name": PersonaPeer, "body": "and then stop"},
		"message": map[string]any{"role": "user", "content": env(`from-session="abc" from-name="`+PersonaPeer+`"`, "and then stop")}})
	for _, it := range ParseLine(5, persona, &Meta{TurnClosed: true}) {
		if it.FromSession != "" {
			t.Fatalf("persona: %+v", it)
		}
	}
}

func TestCrossSessionID(t *testing.T) {
	for in, want := range map[string]string{
		`<cross-session-message from-session="s1" from-name="a">x</cross-session-message>`: "s1",
		`<cross-session-message from-name="a">x</cross-session-message>`:                   "",
		`no envelope from-session="s1"`:                                                    "",
	} {
		if got := CrossSessionID(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
