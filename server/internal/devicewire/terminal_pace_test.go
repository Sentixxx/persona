package devicewire

import (
	"encoding/json"
	"testing"
	"time"
)

func TestTerminalPaceWire(t *testing.T) {
	for _, test := range []struct {
		input string
		pace  TerminalPace
		gap   time.Duration
	}{
		{`"desktop_local"`, TerminalPaceDesktopLocal, 8 * time.Millisecond},
		{`"desktop_remote"`, TerminalPaceDesktopRemote, 16 * time.Millisecond},
		{`"mobile"`, TerminalPaceMobile, 30 * time.Millisecond},
		{`"future"`, "", 30 * time.Millisecond},
		{`null`, "", 30 * time.Millisecond},
		{`{"ms":1}`, "", 30 * time.Millisecond},
	} {
		pace := TerminalPaceDesktopLocal
		if err := json.Unmarshal([]byte(test.input), &pace); err != nil || pace != test.pace || pace.Gap() != test.gap {
			t.Fatalf("pace %s decoded as %q (%v), err = %v", test.input, pace, pace.Gap(), err)
		}
	}
	raw, err := json.Marshal(TerminalPaceParams{SessionID: "s1"})
	if err != nil || string(raw) != `{"session_id":"s1"}` {
		t.Fatalf("legacy pace update = %s, err = %v", raw, err)
	}
}
