package proposaladapt_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/todo/proposal/proposaladapt"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
)

// fixtures are stored records as the store writes them; each replays through Restore and Store unchanged. Add the
// records a real store holds, written as json.Marshal writes them.
var fixtures = []string{
	`{"fingerprint":"fingerprint 1"}`,
}

func TestFixturesReplayUnchanged(t *testing.T) {
	for _, fixture := range fixtures {
		var r proposaladapt.Record
		if err := json.Unmarshal([]byte(fixture), &r); err != nil {
			t.Fatal(err)
		}
		x := domaintest.Ok(t, proposaladapt.Restore(r))
		got, err := json.Marshal(proposaladapt.Store(x))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != fixture {
			t.Errorf("replayed\n%s\nas\n%s", fixture, got)
		}
	}
}

func TestRestoreRefusesWhatTheStoreCannotHold(t *testing.T) {
	r := proposaladapt.Record{}
	got := domaintest.Fails(t, proposaladapt.Restore(r))
	if want := "invalid proposal.fingerprint.empty fingerprint"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
