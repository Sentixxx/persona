package devices

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestPrepareShareCallStripsMixedCaseAndUnicodeReservedFields(t *testing.T) {
	d := &Devices{}
	inputs := []string{
		`{"session_id":"s1","text":"hi","Creation_ID":"spoof","INCARNATION":"spoof","Caller":{"kind":"device"},"Submission":{"id":"sub"},"Owner_Subject":"owner-spoof","Share_Authority":{"generation":9},"Skill_Owner":"spoof"}`,
		"{\"session_id\":\"s1\",\"text\":\"hi\",\"owner_\u017fubject\":\"unicode-spoof\",\"\u017fkill_owner\":\"unicode-spoof\"}",
	}
	for _, input := range inputs {
		for _, method := range []string{"session.send", "session.start"} {
			prepared := json.RawMessage(input)
			if method == "session.send" {
				var err error
				prepared, err = d.prepareSessionSkills(prepared)
				if err != nil {
					t.Fatalf("prepareSessionSkills(%s): %v", input, err)
				}
			}
			out, _, _, err := d.prepareShareCall(context.Background(), devicewire.NodeCall{Method: method, MachineID: "m1"}, prepared)
			if err != nil {
				t.Fatalf("prepareShareCall(%s): %v", method, err)
			}
			var got map[string]any
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("unmarshal prepared %s: %v", method, err)
			}
			for k := range got {
				for _, forbidden := range []string{"creation_id", "incarnation", "caller", "submission", "owner_subject", "share_authority", "skill_owner"} {
					if strings.EqualFold(k, forbidden) {
						t.Fatalf("prepareShareCall(%s) leaked reserved key %q in %s", method, k, string(out))
					}
				}
			}
			if got["text"] != "hi" || got["session_id"] != "s1" {
				t.Fatalf("prepareShareCall(%s) dropped legitimate fields: %s", method, string(out))
			}
		}
	}

	// Explicit skill selection: prepareSessionSkills sets canonical skill_owner, and prepareShareCall must preserve it on session.send.
	skillInput := json.RawMessage(`{"session_id":"s1","text":"<persona-context kind=\"skill\" ref=\"demo\">run</persona-context>"}`)
	withOwner, err := d.prepareSessionSkills(skillInput)
	if err != nil {
		t.Fatalf("prepareSessionSkills(explicit skill): %v", err)
	}
	afterShare, _, _, err := d.prepareShareCall(context.Background(), devicewire.NodeCall{Method: "session.send", MachineID: "m1"}, withOwner)
	if err != nil {
		t.Fatalf("prepareShareCall(explicit skill): %v", err)
	}
	var skillOut map[string]any
	if err := json.Unmarshal(afterShare, &skillOut); err != nil {
		t.Fatal(err)
	}
	if skillOut["skill_owner"] != d.sessionSkillOwner() {
		t.Fatalf("prepareShareCall dropped skill_owner on session.send: got %v, want %q", skillOut["skill_owner"], d.sessionSkillOwner())
	}

	// JSON null and duplicate identical/folded keys must be rejected cleanly without panicking.
	for _, bad := range []string{`null`, `{"session_id":"s1","session_id":null}`, `{"session_id":"s1","Session_ID":"s2"}`} {
		if _, _, _, err := d.prepareShareCall(context.Background(), devicewire.NodeCall{Method: "session.start", MachineID: "m1"}, json.RawMessage(bad)); err == nil {
			t.Fatalf("prepareShareCall(%s) succeeded, want error", bad)
		}
	}
}
