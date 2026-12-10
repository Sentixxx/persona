package evidenceadapt_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidenceadapt"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
)

// fixtures are stored records as the store writes them; each replays through Restore and Store unchanged. Add the
// records a real store holds, written as json.Marshal writes them.
var fixtures = []string{
	`{}`,
	`{"version":"version 2"}`,
}

func TestFixturesReplayUnchanged(t *testing.T) {
	for _, fixture := range fixtures {
		var r evidenceadapt.Record
		if err := json.Unmarshal([]byte(fixture), &r); err != nil {
			t.Fatal(err)
		}
		x := domaintest.Ok(t, evidenceadapt.Restore(r))
		got, err := json.Marshal(evidenceadapt.Store(x))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != fixture {
			t.Errorf("replayed\n%s\nas\n%s", fixture, got)
		}
	}
}
