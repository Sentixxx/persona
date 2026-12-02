package project

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Tag is a name, repository, external reference, or keyword attached to a Project. The zero Tag is empty.
type Tag struct{ tag string }

// ParseTag validates the text carried by a Tag.
func ParseTag(raw string) (out outcome.Of[Tag, Fail]) {
	if !(raw != "" && validText(raw)) {
		return out.Err(invalidPart("project.invalid_tag", "tag"))
	}
	return out.Ok(Tag{tag: raw})
}

// Wire is the text as carried on the wire. Adapters only.
func (v Tag) Wire() string { return v.tag }

// MachineID is the computer a folder signal applies to, or * for every computer. The zero MachineID is empty.
type MachineID struct{ machine string }

// ParseMachineID validates the text carried by a MachineID.
func ParseMachineID(raw string) (out outcome.Of[MachineID, Fail]) {
	if !(raw != "" && validText(raw) && !strings.ContainsAny(raw, " \t\r\n")) {
		return out.Err(invalidPart("project.invalid_machine", "machine"))
	}
	return out.Ok(MachineID{machine: raw})
}

// Wire is the text as carried on the wire. Adapters only.
func (v MachineID) Wire() string { return v.machine }

// FolderPattern is a folder pattern cleaned by the pattern adapter. The zero FolderPattern is empty.
type FolderPattern struct{ folderPattern string }

// ParseFolderPattern validates the text carried by a FolderPattern.
func ParseFolderPattern(raw string) (out outcome.Of[FolderPattern, Fail]) {
	if !(raw != "" && validText(raw)) {
		return out.Err(invalidPart("project.invalid_folder_pattern", "folder.pattern"))
	}
	return out.Ok(FolderPattern{folderPattern: raw})
}

// Wire is the text as carried on the wire. Adapters only.
func (v FolderPattern) Wire() string { return v.folderPattern }

// DirectionID is the conversation that leads a Project. The zero DirectionID is empty.
type DirectionID struct{ direction string }

// ParseDirectionID validates the text carried by a DirectionID.
func ParseDirectionID(raw string) (out outcome.Of[DirectionID, Fail]) {
	if !(validText(raw) && !strings.ContainsAny(raw, " \t\r\n")) {
		return out.Err(invalidPart("project.invalid_direction", "direction"))
	}
	return out.Ok(DirectionID{direction: raw})
}

// Wire is the text as carried on the wire. Adapters only.
func (v DirectionID) Wire() string { return v.direction }

// PoolID is the Project's default execution pool. The zero PoolID is empty.
type PoolID struct{ pool string }

// ParsePoolID validates the text carried by a PoolID.
func ParsePoolID(raw string) (out outcome.Of[PoolID, Fail]) {
	if !(validText(raw) && !strings.ContainsAny(raw, " \t\r\n")) {
		return out.Err(invalidPart("project.invalid_pool", "pool"))
	}
	return out.Ok(PoolID{pool: raw})
}

// Wire is the text as carried on the wire. Adapters only.
func (v PoolID) Wire() string { return v.pool }

// KBSlug is a link to a knowledge-base project. The zero KBSlug is empty.
type KBSlug struct{ kbSlug string }

// ParseKBSlug validates the text carried by a KBSlug.
func ParseKBSlug(raw string) (out outcome.Of[KBSlug, Fail]) {
	if !(validText(raw) && !strings.ContainsAny(raw, " \t\r\n")) {
		return out.Err(invalidPart("project.invalid_kb_slug", "kb.slug"))
	}
	return out.Ok(KBSlug{kbSlug: raw})
}

// Wire is the text as carried on the wire. Adapters only.
func (v KBSlug) Wire() string { return v.kbSlug }

// SubjectID is the ID of a session, to-do, or Inbox item in its source. The zero SubjectID is empty.
type SubjectID struct{ subject string }

// ParseSubjectID validates the text carried by a SubjectID.
func ParseSubjectID(raw string) (out outcome.Of[SubjectID, Fail]) {
	if !(strings.TrimSpace(raw) != "" && len(raw) <= 1024 && validText(raw)) {
		return out.Err(invalidPart("project.invalid_subject", "subject"))
	}
	return out.Ok(SubjectID{subject: raw})
}

// Wire is the text as carried on the wire. Adapters only.
func (v SubjectID) Wire() string { return v.subject }

// Reason is the recorded explanation for a filing. The zero Reason is empty.
type Reason struct{ reason string }

// ParseReason validates the text carried by a Reason.
func ParseReason(raw string) (out outcome.Of[Reason, Fail]) {
	if !(validText(raw)) {
		return out.Err(invalidPart("project.invalid_reason", "reason"))
	}
	return out.Ok(Reason{reason: raw})
}

// Wire is the text as carried on the wire. Adapters only.
func (v Reason) Wire() string { return v.reason }

// Tags is an ordered collection of Project labels. The zero Tags is empty.
type Tags struct{ tags []Tag }

// NewTags copies the labels into a collection.
func NewTags(tags []Tag) (out outcome.Of[Tags, Fail]) {
	for _, tag := range tags {
		if tag == (Tag{}) {
			return out.Err(invalidPart("project.invalid_tag", "tag"))
		}
	}
	return out.Ok(Tags{tags: slices.Clone(tags)})
}

// TagsVisitor is told each label in order.
type TagsVisitor interface{ VisitTag(Tag) }

// Accept tells v each label in order.
func (t Tags) Accept(v TagsVisitor) {
	for _, tag := range t.tags {
		v.VisitTag(tag)
	}
}
