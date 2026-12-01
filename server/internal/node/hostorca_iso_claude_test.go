//go:build orcaiso

package node

// The box probe (#17042) against a real Claude Code in an isolated Orca runtime:
//
//	PERSONA_ORCA_ISO_SERVER=<Orca server install> PERSONA_ORCA_ISO_CLAUDE=<claude binary> \
//	  go test -tags orcaiso -run OrcaIsolatedClaudeBoxProbe ./internal/node/ -v
//
// Claude Code runs in a terminal of the isolated runtime (startOrcaIso: its own HOME, profile and repository) with a
// stand-in Messages API on loopback and a placeholder key: no model, no account, nothing of the user's ~/.claude. It
// answers two turns, so Claude Code (2.1.331 checked) draws its grey suggestion in the box; the probe must see the
// suggestion, leave every kind of draft exactly as it was, and submit nothing.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// claudeStandIn is a stand-in Anthropic Messages API: each turn is answered with one sentence, Claude Code's
// prompt-suggestion request (its last message starts "[SUGGESTION MODE") with suggestion. turns counts the turns.
type claudeStandIn struct {
	*httptest.Server
	mu    sync.Mutex
	turns int
}

func newClaudeStandIn(t *testing.T, suggestion string) *claudeStandIn {
	t.Helper()
	s := &claudeStandIn{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/count_tokens"):
			_, _ = w.Write([]byte(`{"input_tokens":12}`))
			return
		case !strings.HasSuffix(r.URL.Path, "/v1/messages"):
			_, _ = w.Write([]byte(`{}`))
			return
		}
		var body struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		text := "Hello there, all done."
		if n := len(body.Messages); n > 0 && bytes.Contains(body.Messages[n-1].Content, []byte("[SUGGESTION MODE")) {
			text = suggestion
		} else {
			s.mu.Lock()
			s.turns++
			s.mu.Unlock()
		}
		usage := map[string]any{"input_tokens": 12, "output_tokens": 6, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}
		msg := map[string]any{"id": "msg_standin", "type": "message", "role": "assistant", "model": body.Model,
			"stop_reason": nil, "stop_sequence": nil, "usage": usage, "content": []any{}}
		if !body.Stream {
			msg["content"], msg["stop_reason"] = []any{map[string]any{"type": "text", "text": text}}, "end_turn"
			_ = json.NewEncoder(w).Encode(msg)
			return
		}
		w.Header().Set("content-type", "text/event-stream")
		event := func(name string, data any) {
			b, _ := json.Marshal(data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
		}
		event("message_start", map[string]any{"type": "message_start", "message": msg})
		event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
		event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 6}})
		event("message_stop", map[string]any{"type": "message_stop"})
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *claudeStandIn) turnCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turns
}

func TestOrcaIsolatedClaudeBoxProbe(t *testing.T) {
	claude := os.Getenv("PERSONA_ORCA_ISO_CLAUDE")
	if claude == "" {
		t.Skip("PERSONA_ORCA_ISO_CLAUDE is not set: the Claude Code binary to run in the isolated runtime")
	}
	o := startOrcaIso(t)
	ctx := isoCtx(t)
	const suggestion = "run the tests"
	api := newClaudeStandIn(t, suggestion)

	// Claude Code's own settings in the temporary HOME: onboarding done, the placeholder key approved, the repository
	// trusted. Run as `claude` (a link), the name the process scan knows.
	key := "sk-ant-api03-standin-" + strings.Repeat("0", 40)
	cfg := map[string]any{"hasCompletedOnboarding": true, "theme": "dark", "numStartups": 3,
		"customApiKeyResponses": map[string]any{"approved": []string{key[len(key)-20:]}, "rejected": []string{}},
		"projects":              map[string]any{o.repo: map[string]any{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true}}}
	b, _ := json.Marshal(cfg)
	bin := filepath.Join(o.root, "bin")
	for _, err := range []error{os.WriteFile(filepath.Join(o.home, ".claude.json"), b, 0o600), os.MkdirAll(bin, 0o700),
		os.Symlink(claude, filepath.Join(bin, "claude"))} {
		if err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"ANTHROPIC_BASE_URL=" + api.URL, "ANTHROPIC_API_KEY=" + key, "CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=1",
		"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
	created, err := o.h.CreateSlotEnv(ctx, o.space, o.repo, "iso-claude", env)
	if err != nil {
		t.Fatalf("open a terminal: %v", err)
	}
	pane := created.Pane
	o.inFront(t, pane, "cat", false) // the shell is up
	if err := o.h.Run(ctx, pane, shellQuote(filepath.Join(bin, "claude"))); err != nil {
		t.Fatalf("start claude: %v", err)
	}
	box := func() (string, bool) {
		s, err := o.h.Read(isoCtx(t), pane, host.ReadOpts{Source: "visible", Lines: 60})
		if err != nil {
			return "", false
		}
		return tuiPromptText(s)
	}
	waitBox := func(what string, ok func(string) bool) {
		t.Helper()
		waitWithin(t, 60*time.Second, what, func() bool { text, found := box(); return found && ok(text) })
	}
	waitBox("Claude's input box", func(string) bool { return true })
	for _, msg := range []string{"say hello", "again"} {
		before := api.turnCount()
		if err := o.h.Prompt(ctx, pane, msg); err != nil {
			t.Fatalf("send %q: %v", msg, err)
		}
		waitWithin(t, 60*time.Second, "the answer to "+msg, func() bool { return api.turnCount() > before })
	}
	waitBox("Claude's suggestion in the box", func(text string) bool { return text == suggestion })
	turns := api.turnCount()

	probe := func(before string) boxVerdict {
		t.Helper()
		b, err := o.h.PinBox(ctx, pane)
		if err != nil {
			t.Fatalf("pin: %v", err)
		}
		v, why := probeBox(ctx, b, before)
		if v == boxUnclear() {
			t.Fatalf("the probe could not tell %q: %s", before, why)
		}
		return v
	}
	if v := probe(suggestion); v != boxSuggestion() {
		t.Fatalf("Claude's suggestion read as %v", v)
	}
	waitBox("the suggestion back", func(text string) bool { return text == suggestion })

	// Drafts: typed (one line, ending in spaces, two lines pasted). Each is left exactly as it was: a character typed
	// after the probe lands right after the draft's own last one (its spaces kept).
	for _, d := range []struct{ typed, shown string }{
		{"fix the flaky test", "fix the flaky test"},
		{"fix the test   ", "fix the test"},
		{pasteStart + "line one\nline two" + pasteEnd, "line one\nline two"},
	} {
		if err := o.h.SendText(ctx, pane, d.typed); err != nil {
			t.Fatal(err)
		}
		waitBox("the draft "+d.shown, func(text string) bool { return text == d.shown })
		if v := probe(d.shown); v != boxDraft() {
			t.Fatalf("draft %q read as %v", d.shown, v)
		}
		if text, _ := box(); text != d.shown {
			t.Fatalf("draft left as %q, was %q", text, d.shown)
		}
		if err := o.h.SendText(ctx, pane, "Q"); err != nil {
			t.Fatal(err)
		}
		raw := strings.TrimSuffix(strings.TrimPrefix(d.typed, pasteStart), pasteEnd)
		waitBox("the draft as typed, then Q", func(text string) bool { return text == strings.TrimSpace(raw+"Q") })
		if err := o.h.SendText(ctx, pane, strings.Repeat("\x7f", len([]rune(raw))+1)); err != nil {
			t.Fatal(err)
		}
		waitBox("the box empty again", func(text string) bool { return text == suggestion || text == "" })
	}

	// After the probe a slash command goes in over the suggestion: /effort opens its picker.
	waitBox("the suggestion back", func(text string) bool { return text == suggestion })
	if v := probe(suggestion); v != boxSuggestion() {
		t.Fatalf("Claude's suggestion read as %v", v)
	}
	if err := o.h.SendText(ctx, pane, "/effort"); err != nil {
		t.Fatal(err)
	}
	waitBox("/effort in the box", func(text string) bool { return text == "/effort" })
	if err := o.h.SendKeys(ctx, pane, "enter"); err != nil {
		t.Fatal(err)
	}
	o.shows(t, pane, "Esc to cancel", 1)
	if err := o.h.SendKeys(ctx, pane, "esc"); err != nil {
		t.Fatal(err)
	}
	if got := api.turnCount(); got != turns {
		t.Fatalf("%d turns went to the model during the probes", got-turns)
	}
}
