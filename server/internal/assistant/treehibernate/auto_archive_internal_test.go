package treehibernate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A done node's live agent keeps it from auto-archiving only while it can still act or answer: a closing question
// keeps a live agent, never a stopped one.
func TestLiveBlocksAutoArchive(t *testing.T) {
	cases := []struct {
		name string
		ls   proto.Session
		want bool
	}{
		{"idle, nothing asked", proto.Session{Status: proto.StatusIdle}, false},
		{"working", proto.Session{Status: proto.StatusWorking}, true},
		{"starting", proto.Session{Status: proto.StatusIdle, Starting: true}, true},
		{"a card waits", proto.Session{Status: proto.StatusOffline, PendingInteractions: 1}, true},
		{"live and asks", proto.Session{Status: proto.StatusDone, AwaitsReply: true}, true},
		{"offline and asks", proto.Session{Status: proto.StatusOffline, AwaitsReply: true}, false},
		{"interrupted and asks", proto.Session{Status: proto.StatusInterrupted, AwaitsReply: true}, false},
	}
	for _, c := range cases {
		if got := liveBlocksAutoArchive(c.ls); got != c.want {
			t.Errorf("%s: liveBlocksAutoArchive = %v, want %v", c.name, got, c.want)
		}
	}
}
