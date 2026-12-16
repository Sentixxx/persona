package team

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

const (
	lower   = "abcdefghijklmnopqrstuvwxyz0123456789"
	idChars = lower + "ABCDEFGHIJKLMNOPQRSTUVWXYZ_-"
)

// DirectiveID identifies a directive within a turn. The zero DirectiveID is invalid.
type DirectiveID struct{ directive string }

// ParseDirectiveID accepts only the ASCII identifiers allowed in a delivery key.
func ParseDirectiveID(raw string) (out outcome.Of[DirectiveID, Fail]) {
	if len(raw) == 0 || len(raw) > 32 || strings.Trim(raw, idChars) != "" {
		return out.Err(invalidField("directive"))
	}
	return out.Ok(DirectiveID{directive: raw})
}

// Wire is the directive id as the wire carries it. Adapters only.
func (id DirectiveID) Wire() string { return id.directive }

// Route names a destination. The zero Route is invalid.
type Route struct{ route string }

// ParseRoute validates both built-in destinations and optional execution layer names.
func ParseRoute(raw string, allowNew bool) (out outcome.Of[Route, Fail]) {
	if project, ok := strings.CutPrefix(raw, "project:"); ok {
		if len(project) == 0 || len(project) > 128 || strings.Trim(project, idChars+".:/") != "" {
			return out.Err(invalidField("route"))
		}
	} else if raw != "main" && (!allowNew || len(raw) == 0 || len(raw) > 64 ||
		!strings.Contains(lower, raw[:1]) || strings.Trim(raw, lower+"._/-") != "") {
		return out.Err(invalidField("route"))
	}
	return out.Ok(Route{route: raw})
}

// Reuse is the requested session selection mode. The zero Reuse is invalid.
type Reuse struct{ reuse string }

// ParseReuse accepts automatic selection, a new execution layer, or a specific route.
func ParseReuse(raw string) (out outcome.Of[Reuse, Fail]) {
	if raw != "auto" && raw != "new" {
		id, ok := strings.CutPrefix(raw, "route:")
		if !ok || strings.TrimSpace(id) == "" || utf8.RuneCountInString(id) > 64 {
			return out.Err(invalidField("reuse"))
		}
	}
	return out.Ok(Reuse{reuse: raw})
}

// Intent is the work a delegate may perform. The zero Intent is invalid.
type Intent struct{ intent string }

// ParseIntent accepts only the four supported kinds of work.
func ParseIntent(raw string) (out outcome.Of[Intent, Fail]) {
	switch raw {
	case "readonly", "write", "ops", "chat":
		return out.Ok(Intent{intent: raw})
	default:
		return out.Err(invalidField("intent"))
	}
}

func invalidField(name string) Fail {
	return invalid{fail.NewInvalid(fail.NewCode("team."+name+".invalid"), fail.NewPart(name))}
}
