// Package routinesignal compares routine observations and groups simultaneous fires.
//
//persona:layer library
package routinesignal

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// Kind is one of the facts a routine can watch. Its zero value is unknown.
type Kind struct{ name string }

var (
	TodoTransitions = Kind{name: "todo_transitions"}
	NeedsYou        = Kind{name: "needs_you"}
	Failed          = Kind{name: "failed"}
	Inbox           = Kind{name: "inbox"}
	DirtyWorktrees  = Kind{name: "dirty_worktrees"}
)

// ParseKind decodes a signal's exact wire name.
func ParseKind(name string) (Kind, error) {
	switch name {
	case TodoTransitions.name:
		return TodoTransitions, nil
	case NeedsYou.name:
		return NeedsYou, nil
	case Failed.name:
		return Failed, nil
	case Inbox.name:
		return Inbox, nil
	case DirtyWorktrees.name:
		return DirtyWorktrees, nil
	default:
		return Kind{}, fmt.Errorf("unknown routine signal %q", name)
	}
}

// String returns the signal's wire name.
func (k Kind) String() string { return k.name }

// Observation describes a set of items without storing their contents.
type Observation struct {
	count  int
	digest string
}

// Equal reports whether both observations describe the same items.
func (o Observation) Equal(other Observation) bool { return o == other }

type observationJSON struct {
	Count  int    `json:"count"`
	Digest string `json:"digest"`
}

func (o Observation) MarshalJSON() ([]byte, error) {
	return json.Marshal(observationJSON{Count: o.count, Digest: o.digest})
}

func (o *Observation) UnmarshalJSON(data []byte) error {
	stored := observationJSON{Count: o.count, Digest: o.digest}
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	*o = Observation{count: stored.Count, digest: stored.Digest}
	return nil
}

// Observe hashes unordered tuples of item IDs and structured revision data.
func Observe(items [][]string) Observation {
	encoded := make([]string, 0, len(items))
	for _, item := range items {
		raw, _ := json.Marshal(item)
		encoded = append(encoded, string(raw))
	}
	slices.Sort(encoded)
	hash := sha256.New()
	for _, item := range encoded {
		_, _ = hash.Write([]byte(item)) // each tuple has its own JSON delimiters
	}
	return Observation{count: len(items), digest: hex.EncodeToString(hash.Sum(nil))}
}

// Decide admits the first run and any later run with changed or unreadable facts.
// An unreadable kind is absent from now and must not overwrite its last mark.
// It reports changed signals in declaration order, once per kind.
func Decide(declared []Kind, last, now map[Kind]Observation) (run bool, changed []Kind) {
	for _, kind := range declared {
		before, marked := last[kind]
		after, observed := now[kind]
		if (!marked || !observed || !before.Equal(after)) && !slices.Contains(changed, kind) {
			changed = append(changed, kind)
		}
	}
	return len(declared) == 0 || len(changed) > 0, changed
}

// Fire identifies one scheduled occurrence and its destination, if known.
type Fire struct {
	taskID string
	target string
	due    time.Time
}

func NewFire(taskID, target string, due time.Time) Fire {
	return Fire{taskID: taskID, target: target, due: due}
}

func (f Fire) TaskID() string { return f.taskID }
func (f Fire) Target() string { return f.target }
func (f Fire) Due() time.Time { return f.due }

// Group has one primary and the later fires it can cover.
type Group struct {
	primary Fire
	members []Fire
}

func (g Group) Primary() Fire   { return g.primary }
func (g Group) Members() []Fire { return slices.Clone(g.members) }

// Coalesce groups fires in primary order, using each group's first due time as
// the start of its window. A fire without a target is always its own group.
func Coalesce(fires []Fire, window time.Duration) []Group {
	ordered := slices.Clone(fires)
	slices.SortFunc(ordered, func(a, b Fire) int {
		return cmp.Or(a.due.Compare(b.due), cmp.Compare(a.taskID, b.taskID), cmp.Compare(a.target, b.target))
	})
	var groups []Group
	latest := make(map[string]int)
	for _, f := range ordered {
		if f.target != "" {
			if i, ok := latest[f.target]; ok && f.due.Sub(groups[i].primary.due) <= window {
				groups[i].members = append(groups[i].members, f)
				continue
			}
			latest[f.target] = len(groups)
		}
		groups = append(groups, Group{primary: f})
	}
	return groups
}
