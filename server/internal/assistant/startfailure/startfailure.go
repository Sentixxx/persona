// Package startfailure holds the pure wording rules for failed starts.
//
//persona:layer library
package startfailure

import (
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
)

func SessionOwnedByAnyTodo(knownTodos map[string]bool, session proto.Session) bool {
	if session.SessionID != "" && knownTodos[session.SessionID] {
		return true
	}
	for _, alias := range session.Aliases() {
		if alias != "" && knownTodos[alias] {
			return true
		}
	}
	return false
}

func SessionBelongsToOtherTodo(session proto.Session, todoID string, knownTodos map[string]bool) bool {
	creationID := strings.TrimSpace(session.CreationID())
	return SessionOwnedByAnyTodo(knownTodos, session) || creationID != "" && creationID != strings.TrimSpace(todoID)
}

// Text words a coded start failure in the user's language, preserving uncoded node text.
func Text(l i18n.Lang, machine string, s proto.Session) string {
	if s.StartErrorCode == "" {
		return s.StartError
	}
	data := map[string]any{"machine_name": machine}
	for k, v := range s.StartErrorArgs {
		data[k] = v
	}
	if text := apierr.Sentence(l, s.StartErrorCode, data); text != "" {
		return text
	}
	return s.StartError
}

// transientStartWords are failures that read as passing: timeouts, dropped or refused connections, a busy node or
// upstream, and upstream HTTP answers that mean "not now" (404 included: a gateway that has not picked up its route yet).
var transientStartWords = lazyre.New(`(?i)deadline exceeded|timed? ?out|i/o timeout|connection (?:reset|refused|closed|aborted)|` +
	`broken pipe|unexpected eof|\beof\b|temporar(?:y|ily) (?:unavailable|failure)|try again|\bbusy\b|overloaded|` +
	`too many (?:requests|concurrent|starts|sessions)|concurrency limit|rate[- ]limit|no route to host|network is unreachable|` +
	`bad gateway|service unavailable|gateway time-?out|\b(?:http|status|upstream|code)\W{0,3}(?:404|429|5\d\d)\b|\b(?:502|503|504)\b`)

// permanentStartWords are failures that say something definite about the request: retrying them changes nothing.
var permanentStartWords = lazyre.New(`(?i)does not exist|no such file|not a directory|permission denied|not permitted|` +
	`\binvalid\b|unknown (?:launcher|permission|effort|agent)|unsupported|not installed|unauthori[sz]ed|forbidden|` +
	`authenticat|api key|usage limit|quota`)

// ReadsPassing reports whether words describe a passing failure without a definite refusal.
func ReadsPassing(text string) bool {
	if permanentStartWords.MatchString(text) {
		return false
	}
	return transientStartWords.MatchString(text)
}

// WorkspaceRetryable allows retry only when an uncertain workspace start carries a recoverable failure reason.
func WorkspaceRetryable(code, reason string) bool {
	r := strings.TrimSpace(reason)
	return code == "operation_unknown" && r != "" &&
		!strings.HasPrefix(r, proto.CodeAgentStartStalled+":") &&
		!strings.HasPrefix(r, proto.CodeShellWaiting+":") &&
		!strings.HasPrefix(r, proto.CodeStartLineRejected+":")
}

// LauncherSpecific keeps guessed timeouts transient while a coded registration timeout may suggest another launcher.
func LauncherSpecific(kind string, coded bool) bool {
	switch kind {
	case "auth", "model_route", "usage_limit":
		return true
	case "timeout":
		return coded
	}
	return false
}
