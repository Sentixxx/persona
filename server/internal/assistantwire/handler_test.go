package assistantwire

import (
	"encoding/json"
	"testing"
)

func TestUserSpokePersonInputCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name           string
		raw            string
		wireValue      string
		wantValid      bool
		wantEngagement bool
	}{
		{"older hub", `{"session_id":"s1"}`, "", false, true},
		{"person", `{"session_id":"s1","sender":"person"}`, `"person"`, true, true},
		{"other sender", `{"session_id":"s1","sender":"other"}`, `"other"`, true, false},
		{"unknown sender", `{"session_id":"s1","sender":"future"}`, `"future"`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p UserSpokeParams
			if err := json.Unmarshal([]byte(tc.raw), &p); err != nil {
				t.Fatal(err)
			}
			if got := p.Sender.Valid(); got != tc.wantValid {
				t.Fatalf("Sender.Valid() = %t, want %t", got, tc.wantValid)
			}
			if got := p.CountsAsPersonInput(); got != tc.wantEngagement {
				t.Fatalf("CountsAsPersonInput() = %t, want %t", got, tc.wantEngagement)
			}
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if got := string(fields["sender"]); got != tc.wireValue {
				t.Fatalf("sender = %q, want %q in %s", got, tc.wireValue, raw)
			}
		})
	}
}
