package startfailure

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A failed start's start_error in the apps' lists is the hub's sentence for its code, in the user's language and
// naming the machine; one without a code stays the node's text.
func TestStartErrorTextWordsTheCode(t *testing.T) {
	sess := proto.Session{StartError: "the new tab's shell (bash) has no command work", StartErrorCode: proto.CodeLauncherMissing,
		StartErrorArgs: map[string]string{"launcher": "work", "where": "terminal", "pane_shell": "bash", "launcher_shell": "zsh", "rc_file": "~/.zshrc"}}
	if got := Text("en", "Lab box", sess); !strings.Contains(got, "new terminal tabs on Lab box (bash) has no command “work”") {
		t.Errorf("en: %q", got)
	}
	if got := Text("ja", "Lab box", sess); !strings.Contains(got, "Lab box の新しいターミナルタブ（bash）には「work」") {
		t.Errorf("ja: %q", got)
	}
	sess.StartErrorCode = "something_else"
	if got := Text("en", "Lab box", sess); got != sess.StartError {
		t.Errorf("an unknown code: %q", got)
	}
}

func TestLauncherSpecificTimeout(t *testing.T) {
	if LauncherSpecific("timeout", false) || !LauncherSpecific("timeout", true) {
		t.Fatal("only a coded launcher timeout should suggest a switch")
	}
}

func TestSessionBelongsToOtherTodo(t *testing.T) {
	known := map[string]bool{"sess-closed-todo": true, "alias-closed": true}
	closedDirect := proto.Session{SessionID: "sess-closed-todo"}
	if !SessionBelongsToOtherTodo(closedDirect, "todo_new", known) {
		t.Error("expected session linked to a closed todo to be rejected")
	}
	closedAlias := proto.Session{SessionID: "pane-row"}
	closedAlias.SetAliases([]string{"alias-closed"})
	if !SessionBelongsToOtherTodo(closedAlias, "todo_new", known) {
		t.Error("expected session whose alias belonged to a closed todo to be rejected")
	}
	otherCreation := proto.Session{SessionID: "sess-other"}
	otherCreation.SetCreationID("todo_other")
	if !SessionBelongsToOtherTodo(otherCreation, "todo_new", nil) {
		t.Error("expected session carrying another todo's creation_id to be rejected")
	}
	ownCreation := proto.Session{SessionID: "sess-own"}
	ownCreation.SetCreationID("todo_new")
	if SessionBelongsToOtherTodo(ownCreation, "todo_new", known) {
		t.Error("expected unlinked session carrying this todo's creation_id to be allowed")
	}
}
