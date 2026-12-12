package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAutomatedMessageSourceTurnBoundaries(t *testing.T) {
	fire := proto.Item{ID: "fire", Role: "system", Wake: true, NativeLoopID: "job"}
	end := proto.Item{Kind: "turn_duration"}
	for _, source := range []*proto.MessageSource{
		{Kind: proto.SourceSupervision, ConversationID: "supervisor"},
		{Kind: proto.SourceConversation, ConversationID: "peer", Title: "Peer"},
		{Kind: proto.SourceNotice, Title: "Notice"},
	} {
		persisted := prompts.MessageSourceText("Review the update.", source)
		for _, item := range []proto.Item{
			{Role: "user", Kind: proto.KindText, Source: source, Text: "Review the update."},
			{Role: "user", Kind: proto.KindText, Text: persisted},
		} {
			if isRewindSnapshotUserItem(item) || !externalHandoffItem(item) || nativeLoopStart([]proto.Item{fire, item, end}).ID != fire.ID {
				t.Fatalf("automated item counted as owner input: %+v", item)
			}
			_, _, _, turns := extractTodoHandoffTranscript([]proto.Item{item})
			if len(turns) != 1 || turns[0].Speaker != "persona" {
				t.Fatalf("automated handoff attribution: %+v", turns)
			}
		}
		for _, item := range []proto.Item{
			{Role: "user", Kind: proto.KindText, Text: "Stop the check."},
			{Role: "user", Kind: proto.KindText, Text: prompts.ProtectUserMessage(persisted)},
			{Role: "user", Kind: proto.KindText, ClientMsgID: "owner", Text: persisted},
		} {
			if !isRewindSnapshotUserItem(item) || nativeLoopStart([]proto.Item{fire, item, end}).ID != "" {
				t.Fatalf("missed owner input: %+v", item)
			}
			if externalHandoffItem(item) != (item.ClientMsgID != "") {
				t.Fatalf("unexpected handoff trust: %+v", item)
			}
		}
	}
	if isRewindSnapshotUserItem(proto.Item{Role: "user", Kind: proto.KindText, Queued: true}) ||
		nativeLoopStart([]proto.Item{fire, {Wake: true}, end}).ID != "" || nativeLoopStart([]proto.Item{fire, end, end}).ID != "" {
		t.Fatal("queued input or later turn crossed the boundary")
	}
}
