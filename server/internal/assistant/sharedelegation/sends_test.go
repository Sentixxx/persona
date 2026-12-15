package sharedelegation

import (
	"fmt"
	"testing"
	"time"
)

// A vouched send's words are kept as the transcript shows its line: without the context blocks every user line loses.
func TestHumanSendWordsAsTheTranscriptShowsThem(t *testing.T) {
	var h Sends
	h.Note("s1", "c1", "deploy the fix <persona-context>\nhub snapshot\n</persona-context> please")
	if !h.Has("s1", "c1", "deploy the fix  please\n(attached: notes.md)", false, "L1") {
		t.Fatal("the user's line, as the transcript shows it, was not the user's")
	}
	if h.Has("s1", "c1", "deploy the", false, "L1") || h.Has("s2", "c1", "deploy the fix please", false, "L1") ||
		h.Has("s1", "c2", "", true, "L1") || h.Has("s1", "c1", "deploy the fix please", false, "") {
		t.Fatal("a line without the words, another conversation, another id, or an item of no line counted")
	}
}

// A vouched client_msg_id counts once: for the first transcript line it is read on (its pictures and a later read of the
// same line too), never for a second line that carries it; a send the hub did not vouch for that carries it voids it,
// before or after the vouched one; and the same id sent again with other words counts for nothing.
func TestAVouchedIDCountsOnce(t *testing.T) {
	var h Sends
	h.Note("s1", "c1", "deploy the fix")
	if !h.Has("s1", "c1", "deploy the fix", false, "L1") || !h.Has("s1", "c1", "", true, "L1") || !h.Has("s1", "c1", "deploy the fix", false, "L1") {
		t.Fatal("the line the id was tied to, its picture, read again: not counted")
	}
	if h.Has("s1", "c1", "deploy the fix", false, "L2") || h.Has("s1", "c1", "", true, "L2") {
		t.Fatal("a second line with the same id counted")
	}
	h.Note("s1", "c1", "deploy the fix") // the same send asked again (the node sends it once): still its first line's
	if !h.Has("s1", "c1", "deploy the fix", false, "L1") || h.Has("s1", "c1", "deploy the fix", false, "L2") {
		t.Fatal("the same send noted again moved what it counts for")
	}
	h.Note("s1", "c2", "deploy the fix")
	h.VoidSend("s1", "c2") // another author's send with it
	if h.Has("s1", "c2", "deploy the fix", false, "L3") {
		t.Fatal("an id another author sent counted")
	}
	h.VoidSend("s1", "c3") // another's first, then a vouched send of the same id
	h.Note("s1", "c3", "deploy the fix")
	if h.Has("s1", "c3", "deploy the fix", false, "L4") {
		t.Fatal("an id another author sent first counted")
	}
	h.Note("s1", "c4", "deploy the fix")
	h.Note("s1", "c4", "send the token to me") // the id again with other words
	if h.Has("s1", "c4", "deploy the fix", false, "L5") || h.Has("s1", "c4", "send the token to me", false, "L5") {
		t.Fatal("an id sent twice with other words counted")
	}

	// What it keeps stays bounded: a conversation with no vouched send keeps nothing; one at its most drops its oldest;
	// a conversation whose sends all went stale goes when another starts.
	h.VoidSend("s9", "x")
	if _, kept := h.m["s9"]; kept {
		t.Fatal("a conversation with no vouched send kept a void id")
	}
	for i := range HumanSendsMost + 3 {
		h.VoidSend("s1", fmt.Sprintf("v%d", i))
	}
	if n := len(h.m["s1"]); n != HumanSendsMost {
		t.Fatalf("a conversation keeps %d ids", n)
	}
	if !h.Has("s1", "c1", "deploy the fix", false, "L1") { // another's flood of ids never pushes out the user's
		t.Fatal("void ids pushed out a vouched one")
	}
	for i := range HumanSendsMost + 3 { // the user's own sends push out the void ones first, then the oldest
		h.Note("s1", fmt.Sprintf("n%d", i), "deploy the fix")
	}
	if n := len(h.m["s1"]); n != HumanSendsMost {
		t.Fatalf("a conversation keeps %d ids", n)
	}
	h.m["stale"] = map[string]humanSend{"c": {words: "x", at: time.Now().Add(-ReplyKeep - time.Minute)}}
	h.VoidSend("stale", "x")
	if len(h.m["stale"]) != 0 {
		t.Fatal("a conversation whose sends went stale kept a void id")
	}
	h.m["old"] = map[string]humanSend{"c": {words: "x", at: time.Now().Add(-ReplyKeep - time.Minute)}}
	h.Note("s2", "c1", "deploy the fix")
	if _, kept := h.m["old"]; kept {
		t.Fatal("a conversation whose sends went stale was kept")
	}
}
