package nodegraphwire

import (
	"strings"
	"testing"
)

func TestNodeIDRoundTrip(t *testing.T) {
	cases := []NodeID{
		SessionNodeID("box", "s-1"),
		ProjectNodeID("work"),
		PoolNodeID("gpu"),
		TodoNodeID("todo-1"),
		MachineNodeID("box"),
		RepoNodeID("box", "/src/app"),
		WorktreeNodeID("box", "/worktrees/w1"),
		InboxItemNodeID("inbox-1"),
		ChannelNodeID("github", "org/repo#1"),
		ExternalNodeID(),
		// A kind no build lists parses like any other, and an entity keeps its own colons.
		NewNodeID("ext.wiki-page", "space", "home"),
		NewNodeID("calendar_event", "", "2026:w49"),
	}
	for _, want := range cases {
		got, err := ParseNodeID(want.String())
		if err != nil {
			t.Fatalf("ParseNodeID(%q): %v", want.String(), err)
		}
		if got != want {
			t.Fatalf("ParseNodeID(%q) = %+v, want %+v", want.String(), got, want)
		}
	}
	for _, bad := range []string{"", "session", "session:box", ":box:s", "session:box:", "Session:box:s", "my kind:box:s", "9lives:box:s"} {
		if _, err := ParseNodeID(bad); err == nil {
			t.Fatalf("ParseNodeID(%q) unexpectedly succeeded", bad)
		}
	}
	if !(NodeID{}).IsZero() {
		t.Fatal("zero NodeID should report IsZero")
	}
	if SessionNodeID("box", "s").IsZero() {
		t.Fatal("non-zero NodeID should not report IsZero")
	}
}

// The grammar is the whole rule: a name passes for its spelling, not for being one a build knows.
func TestValidName(t *testing.T) {
	for _, good := range []string{"a", "session", "inbox_item", "kb_doc", "ext.wiki-page", "v2", "a.b.c", "x-1_y.z", strings.Repeat("a", 64)} {
		if !ValidName(good) {
			t.Errorf("ValidName(%q) = false", good)
		}
	}
	for _, bad := range []string{
		"", " ", "Session", "sEssion", "1st", "_private", ".hidden", "-dash",
		"a:b", "a|b", "a b", "a/b", "a\n", " a", "a ", "café", strings.Repeat("a", 65),
	} {
		if ValidName(bad) {
			t.Errorf("ValidName(%q) = true", bad)
		}
	}
	// Every vocabulary answers by the one grammar.
	const custom, broken = "ext.custom-1", "Not Valid"
	if !NodeKind(custom).Valid() || !NodeState(custom).Valid() || !ConnectionKind(custom).Valid() ||
		!EdgeSource(custom).Valid() || !Perm(custom).Valid() || !SignalKind(custom).Valid() {
		t.Errorf("%q is not valid in every vocabulary", custom)
	}
	if NodeKind(broken).Valid() || NodeState(broken).Valid() || ConnectionKind(broken).Valid() ||
		EdgeSource(broken).Valid() || Perm(broken).Valid() || SignalKind(broken).Valid() {
		t.Errorf("%q is valid in some vocabulary", broken)
	}
}

// The names Persona's own components write are ordinary members of the open vocabularies: each is well formed, so the
// graph needs no list of them to accept them.
func TestWellKnownVocabularyIsWellFormed(t *testing.T) {
	var names []string
	for _, k := range []NodeKind{KindSession, KindProject, KindWorktree, KindRepo, KindMachine, KindPool, KindTodo, KindInboxItem, KindKBDoc, KindChannel} {
		names = append(names, string(k))
	}
	for _, s := range []NodeState{StateDormant, StateStarting, StateLive, StateHibernated, StateTerminal, StateActive} {
		names = append(names, string(s))
	}
	for _, k := range []ConnectionKind{ConnParent, ConnSiblingShare, ConnQuoteGrant, ConnManages, ConnBelongsTo, ConnWorkspace, ConnRunsOn, ConnLease, ConnContinues, ConnWorksOn, ConnAttachedTo} {
		names = append(names, string(k))
	}
	for _, s := range []EdgeSource{SourceUser, SourceOwnerLock, SourceExplicitBinding, SourceRule, SourceModel, SourceRuntime, SourceImport} {
		names = append(names, string(s))
	}
	for _, p := range []Perm{PermRead, PermWrite, PermMessage, PermManage, PermOutbound} {
		names = append(names, string(p))
	}
	for _, k := range []SignalKind{SignalRetryDue, SignalHibernateDue, SignalHandoverPrompt, SignalHandoverFinish, SignalReportDeliver, SignalOutboundDispatch, SignalNodeWake} {
		names = append(names, string(k))
	}
	for _, name := range names {
		if !ValidName(name) {
			t.Errorf("well-known name %q is not well formed", name)
		}
	}
}
