package voice

import (
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestTypedVoiceLineFailureIsLocalized(t *testing.T) {
	for lang, want := range map[i18n.Lang]string{
		i18n.En:     "The voice connection dropped. Your message wasn't sent.",
		i18n.ZhHans: "语音连接中断，消息没有发出去。",
		i18n.Ja:     "音声接続が切れたため、メッセージを送信できませんでした。",
	} {
		t.Run(string(lang), func(t *testing.T) {
			up := newFakeUpstream(t, func(u *fakeUpstream, conn *websocket.Conn, frame map[string]any) {
				if frame["type"] == "session.start" {
					u.send(conn, map[string]any{"type": "session.started", "session": map[string]any{}})
				}
			})
			pl := testPlugin(t, liveProvider(up), agentHub(t).server(t))
			a := dialApp(t, pl, boundStart("a1", nil), http.Header{extwire.HeaderLang: {string(lang)}})
			a.until(ofType("ready"))

			// Drive one typed frame while the upstream can't accept it. Keep the socket to the app open.
			var call *conversation
			pl.open.Range(func(key, _ any) bool {
				call = key.(*conversation)
				return false
			})
			if call == nil {
				t.Fatal("call was not registered")
			}
			call.mu.Lock()
			call.ready = false
			call.gate.caption = time.Now()
			call.mu.Unlock()
			a.send(map[string]any{"type": "audio_capabilities", "echo_cancellation": false})
			a.send(map[string]any{"type": "text", "text": "Keep a copy"})
			got := a.until(ofType("error"))
			if got["code"] != codeTextNotSent || got["fatal"] != false || got["message"] != want {
				t.Fatalf("error frame = %v, want code %q and %q", got, codeTextNotSent, want)
			}
			call.mu.Lock()
			defer call.mu.Unlock()
			if !call.gate.echoes || !call.gate.caption.IsZero() {
				t.Fatal("the updated echo capability did not reset the speech gate")
			}
		})
	}
}
