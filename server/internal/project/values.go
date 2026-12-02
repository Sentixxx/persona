package project

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// ProjectID is a URL-safe project slug. The zero ProjectID is no project.
type ProjectID struct{ project string }

// ParseProjectID accepts lower-case letters and digits, with internal dashes or underscores.
func ParseProjectID(raw string) (out outcome.Of[ProjectID, Fail]) {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	const separators = "-_"
	valid := len(raw) > 0 && len(raw) <= 128 && strings.Trim(raw, letters+separators) == "" &&
		strings.Trim(raw, separators) == raw
	switch raw {
	case "general", "assignments", "unsorted":
		valid = false
	}
	if !valid {
		return out.Err(invalidPart("project.invalid_id", "id"))
	}
	return out.Ok(ProjectID{project: raw})
}

// Wire is the project ID as carried on the wire. Adapters only.
func (p ProjectID) Wire() string { return p.project }

// Name is a Project's display name. The zero Name is missing its text.
type Name struct{ name string }

// ParseName accepts a name of at most 80 runes after trimming surrounding space.
func ParseName(raw string) (out outcome.Of[Name, Fail]) {
	raw = strings.TrimSpace(raw)
	if raw == "" || !validText(raw) || utf8.RuneCountInString(raw) > 80 {
		return out.Err(invalidPart("project.invalid_name", "name"))
	}
	return out.Ok(Name{name: raw})
}

// Wire is the display name. Adapters only.
func (n Name) Wire() string { return n.name }

// Description describes the Project. The zero Description is empty.
type Description struct{ description string }

// ParseDescription accepts a description, including empty text.
func ParseDescription(raw string) (out outcome.Of[Description, Fail]) {
	if !validText(raw) {
		return out.Err(invalidPart("project.invalid_description", "description"))
	}
	return out.Ok(Description{description: raw})
}

// Wire is the description. Adapters only.
func (d Description) Wire() string { return d.description }

// Scope describes what belongs in the Project. The zero Scope is empty.
type Scope struct{ scope string }

// ParseScope accepts free text, including empty text.
func ParseScope(raw string) (out outcome.Of[Scope, Fail]) {
	if !validText(raw) {
		return out.Err(invalidPart("project.invalid_scope", "scope"))
	}
	return out.Ok(Scope{scope: raw})
}

// Wire is the scope text. Adapters only.
func (s Scope) Wire() string { return s.scope }

// Version is the Project's revision and timestamps. The zero Version is no version.
type Version struct {
	revision  Revision
	createdAt instant.Instant
	updatedAt instant.Instant
}

// Revision is a stored Project's version number. The zero Revision is no revision.
type Revision struct{ revision int64 }

// ParseRevision accepts a positive version number.
func ParseRevision(raw int64) (out outcome.Of[Revision, Fail]) {
	if raw < 1 {
		return out.Err(invalidPart("project.invalid_revision", "revision"))
	}
	return out.Ok(Revision{revision: raw})
}

// Wire is the revision number. Adapters only.
func (r Revision) Wire() int64 { return r.revision }

// NewVersion records a revision and its ordered timestamps.
func NewVersion(revision Revision, createdAt, updatedAt instant.Instant) (out outcome.Of[Version, Fail]) {
	if revision == (Revision{}) || !createdAt.Known() || !updatedAt.Known() || updatedAt.Before(createdAt) {
		return out.Err(invalidPart("project.invalid_version", "version"))
	}
	return out.Ok(Version{revision: revision, createdAt: createdAt, updatedAt: updatedAt})
}

// VersionVisitor receives the stored revision and timestamps.
type VersionVisitor interface {
	VisitVersion(Revision, instant.Instant, instant.Instant)
}

// Accept tells v the revision and timestamps.
func (v Version) Accept(visitor VersionVisitor) {
	if v.revision == (Revision{}) {
		defect.Raise("project.Version.Accept", "the zero Version")
	}
	visitor.VisitVersion(v.revision, v.createdAt, v.updatedAt)
}

func validText(raw string) bool { return utf8.ValidString(raw) && !strings.ContainsRune(raw, 0) }

func invalidPart(code, part string) Fail {
	return invalid{fail.NewInvalids(fail.NewInvalid(fail.NewCode(code), fail.NewPart(part)))}
}
