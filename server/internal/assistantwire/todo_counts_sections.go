package assistantwire

import (
	"bytes"
	"slices"
	"strconv"

	"github.com/nwverse/persona/server/internal/wireids"
)

// field is the count of section in s; nil for a section this side does not know.
func (s *TodoCountsSections) field(section TodoListSection) *int {
	switch section {
	case TodoListSectionNeedsYou:
		return &s.NeedsYou
	case TodoListSectionCanWait:
		return &s.CanWait
	case TodoListSectionWorking:
		return &s.Working
	case TodoListSectionWaiting:
		return &s.Waiting
	case TodoListSectionTodo:
		return &s.Todo
	case TodoListSectionJustFinished:
		return &s.JustFinished
	case TodoListSectionSomeday:
		return &s.Someday
	case TodoListSectionDone:
		return &s.Done
	}
	return nil
}

// Of is the rows counted in section; 0 for a section this side does not know.
func (s TodoCountsSections) Of(section TodoListSection) int {
	if p := s.field(section); p != nil {
		return *p
	}
	return 0
}

// Add counts n more rows in section. False, and nothing counted, for a section this side does not know (x-unknown
// count: the caller counts it as unknown).
func (s *TodoCountsSections) Add(section TodoListSection, n int) bool {
	p := s.field(section)
	if p == nil {
		return false
	}
	*p += n
	return true
}

// sectionsByName are the sections in the order of their names: the order the map TodoCounts.sections was before it
// became a struct wrote them in, which MarshalJSON keeps so the bytes on the wire stay as they were.
var sectionsByName = func() []TodoListSection {
	out := slices.Clone(TodoListSections)
	slices.Sort(out)
	return out
}()

// MarshalJSON writes every section, 0 included, in the order of their names, byte for byte as the map it replaced.
func (s TodoCountsSections) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, section := range sectionsByName {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Quote(string(section)))
		b.WriteByte(':')
		b.WriteString(strconv.Itoa(s.Of(section)))
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// HasKey: l is a row's line 2 with key k; false for nil. TodoLine.key stays a string (a timeline entry's line takes
// the keys of spec/fixtures/todo-rounds), so a row's line is compared with its closed keys here.
func (l *TodoLine) HasKey(k TodoLineKey) bool {
	return l != nil && l.Key == string(k)
}

// TodoRunRefOf is the run machine/session: where a session's ids, read as strings off a link or the session list,
// become the view's IDs.
func TodoRunRefOf(machine, session string) *TodoRunRef {
	return &TodoRunRef{MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(session)}
}
