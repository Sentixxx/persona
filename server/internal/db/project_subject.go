package db

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var ErrProjectSubject = errors.New("invalid project subject")

// ProjectSubject holds a validated canonical key and the keys that can precede it.
// Use ResolveProjectSubject to construct it before entering a store transaction.
type ProjectSubject struct {
	kind string
	id   assistantwire.ProjectSubjectID
	ids  []string
}

// ResolveProjectSubject resolves a session's machine and its known aliases.
// A nil resolver checks the key's format without resolving machines.
func ResolveProjectSubject(kind, id string, resolveMachine func(string) (string, []string)) (ProjectSubject, error) {
	if !validProjectSubjectKind(kind) || !validProjectSubjectID(id) {
		return ProjectSubject{}, ErrProjectSubject
	}
	if kind != "session" {
		return ProjectSubject{kind: kind, id: assistantwire.ProjectSubjectID(id), ids: []string{id}}, nil
	}
	var ref [2]string
	if json.Unmarshal([]byte(id), &ref) != nil || strings.TrimSpace(ref[0]) == "" ||
		strings.TrimSpace(ref[1]) == "" || id != ProjectSessionKey(ref[0], ref[1]) {
		return ProjectSubject{}, ErrProjectSubject
	}
	machine := ref[0]
	var aliases []string
	if resolveMachine != nil {
		machine, aliases = resolveMachine(ref[0])
	}
	canonical := ProjectSessionKey(machine, ref[1])
	if strings.TrimSpace(machine) == "" || !utf8.ValidString(machine) || !validProjectSubjectID(canonical) {
		return ProjectSubject{}, ErrProjectSubject
	}
	ids := []string{id, canonical}
	for _, alias := range aliases {
		if strings.TrimSpace(alias) != "" && utf8.ValidString(alias) {
			if key := ProjectSessionKey(alias, ref[1]); validProjectSubjectID(key) {
				ids = append(ids, key)
			}
		}
	}
	slices.Sort(ids)
	return ProjectSubject{kind: kind, id: assistantwire.ProjectSubjectID(canonical), ids: slices.Compact(ids)}, nil
}

// ProjectSessionKey encodes the persisted session identity used by both stores.
func ProjectSessionKey(machine, session string) string {
	raw, _ := json.Marshal([2]string{machine, session})
	return string(raw)
}

func validProjectSubjectKind(kind string) bool {
	return kind == "session" || kind == "todo" || kind == "inbox_item"
}

func validProjectSubjectID(id string) bool {
	return strings.TrimSpace(id) != "" && len(id) <= 1024 && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

func (s ProjectSubject) Canonical() (string, assistantwire.ProjectSubjectID) { return s.kind, s.id }

func (s ProjectSubject) StorageIDs() []string { return slices.Clone(s.ids) }

// Bind sets the persisted subject independently of any input or decision callback.
func (s ProjectSubject) Bind(a assistantwire.ProjectAssignment) assistantwire.ProjectAssignment {
	a.SubjectKind, a.SubjectID = s.kind, s.id
	return a
}

// ProjectFiling pairs a proposal with its resolved subject for assignment or import.
type ProjectFiling struct {
	subject         ProjectSubject
	assignment      assistantwire.ProjectAssignment
	projectRevision int64
	rulesetRevision int64
}

func (s ProjectSubject) Filing(a assistantwire.ProjectAssignment) ProjectFiling {
	return ProjectFiling{subject: s, assignment: s.Bind(a)}
}

func (f ProjectFiling) Subject() ProjectSubject { return f.subject }

func (f ProjectFiling) Assignment() assistantwire.ProjectAssignment { return f.assignment }

// AtProjectRevision ties an automatic filing to the project definition that matched its evidence.
func (f ProjectFiling) AtProjectRevision(revision int64) ProjectFiling {
	f.projectRevision = revision
	return f
}

// AtRulesetRevision prevents a superseded sort pass from writing after a ruleset edit.
func (f ProjectFiling) AtRulesetRevision(revision int64) ProjectFiling {
	f.rulesetRevision = revision
	return f
}

func (f ProjectFiling) ValidateRulesetRevision(revision int64) error {
	if f.rulesetRevision != 0 && f.rulesetRevision != revision {
		return ErrProjectConflict
	}
	return nil
}

// ValidateTarget checks the current target while the store holds its write protection.
func (f ProjectFiling) ValidateTarget(status string, revision int64) error {
	if status != "active" || f.projectRevision != 0 && revision != f.projectRevision {
		return ErrProjectConflict
	}
	return nil
}

const ProjectAliasReconciliationActor = "alias_reconciliation"

// Reconcile chooses the surviving row. It preserves the original keys so the
// caller can remove the losers and move the winner to its canonical key.
func (s ProjectSubject) Reconcile(rows []assistantwire.ProjectAssignment) (assistantwire.ProjectAssignment, []assistantwire.ProjectAssignment) {
	if len(rows) == 0 {
		return assistantwire.ProjectAssignment{}, nil
	}
	winner := slices.MaxFunc(rows, s.compareAssignments)
	losers := make([]assistantwire.ProjectAssignment, 0, len(rows)-1)
	for _, a := range rows {
		if a.SubjectID != winner.SubjectID {
			losers = append(losers, a)
		}
	}
	return winner, losers
}

func (s ProjectSubject) compareAssignments(a, b assistantwire.ProjectAssignment) int {
	aRank, bRank := projectFilingRank(a), projectFilingRank(b)
	aAt, bAt := a.UpdatedAt.Truncate(time.Microsecond), b.UpdatedAt.Truncate(time.Microsecond)
	switch {
	case aRank != bRank:
		return aRank - bRank
	case !aAt.Equal(bAt):
		return aAt.Compare(bAt)
	case a.SubjectID == s.id && b.SubjectID != s.id:
		return 1
	case b.SubjectID == s.id && a.SubjectID != s.id:
		return -1
	default:
		return strings.Compare(string(b.SubjectID), string(a.SubjectID))
	}
}

// ProjectRemoval keeps the raw session key of a legacy removal.
type ProjectRemoval struct {
	SessionKey string
	At         time.Time
}

// SuppressedImport reports whether a newer legacy removal precedes this reconciliation.
func SuppressedImport(a assistantwire.ProjectAssignment, removal time.Time) bool {
	return a.Source == "import" && removal.Truncate(time.Microsecond).After(a.UpdatedAt.Truncate(time.Microsecond))
}

func projectFilingRank(a assistantwire.ProjectAssignment) int {
	if !a.Locked {
		return 0
	}
	if a.Source == "user" {
		return 2
	}
	return 1
}
