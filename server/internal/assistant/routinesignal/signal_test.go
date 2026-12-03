package routinesignal

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestDecide(t *testing.T) {
	names := []string{"todo_transitions", "needs_you", "failed", "inbox", "dirty_worktrees"}
	kinds := []Kind{TodoTransitions, NeedsYou, Failed, Inbox, DirtyWorktrees}
	baseline := make(map[Kind]Observation)
	for i, name := range names {
		kind, err := ParseKind(name)
		if kind != kinds[i] || kind.String() != name || err != nil {
			t.Fatalf("ParseKind(%q) = %v, %v", name, kind, err)
		}
		baseline[kind] = Observe([][]string{{"item", "before"}})
	}
	if _, err := ParseKind("unknown"); err == nil {
		t.Fatal("unknown signal accepted")
	}
	check := func(declared []Kind, last, now map[Kind]Observation, run bool, changed []Kind) {
		t.Helper()
		gotRun, gotChanged := Decide(declared, last, now)
		if gotRun != run || !slices.Equal(gotChanged, changed) {
			t.Fatalf("decision = (%v, %v), want (%v, %v)", gotRun, gotChanged, run, changed)
		}
	}
	for _, tc := range []struct {
		name      string
		last, now map[Kind]Observation
		run       bool
		changed   []Kind
	}{
		{"first run", nil, baseline, true, kinds},
		{"no change", baseline, baseline, false, nil},
		{"unreadable", baseline, nil, true, kinds},
	} {
		t.Run(tc.name, func(t *testing.T) { check(kinds, tc.last, tc.now, tc.run, tc.changed) })
	}
	for i, kind := range kinds {
		t.Run(names[i], func(t *testing.T) {
			now := make(map[Kind]Observation)
			for key, mark := range baseline {
				now[key] = mark
			}
			now[kind] = Observe([][]string{{"item", "after"}})
			check(kinds, baseline, now, true, []Kind{kind})
			delete(now, kind)
			check(kinds, now, baseline, true, []Kind{kind})
		})
	}
	check(nil, nil, nil, true, nil)
}

func TestObserve(t *testing.T) {
	first := Observe([][]string{{"a", "bc"}, {"d", "e"}})
	if first.count != 2 || !first.Equal(Observe([][]string{{"d", "e"}, {"a", "bc"}})) {
		t.Fatal("observation depends on input order")
	}
	if first.Equal(Observe([][]string{{"ab", "c"}, {"d", "e"}})) {
		t.Fatal("observation loses tuple field boundaries")
	}
}

func TestObservationJSON(t *testing.T) {
	const existing = `{"count":2,"digest":"example"}`
	var got Observation
	if err := json.Unmarshal([]byte(existing), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Equal(Observation{count: 2, digest: "example"}) {
		t.Fatalf("decoded observation = %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != existing {
		t.Fatalf("encoded observation = %s, want %s", raw, existing)
	}
}

func TestCoalesce(t *testing.T) {
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	fire := func(id, target string, minute int) Fire {
		return NewFire(id, target, now.Add(time.Duration(minute)*time.Minute))
	}
	a, b, c, d := fire("a", "one", 0), fire("b", "one", 0), fire("c", "one", 5), fire("d", "one", 6)
	if a.TaskID() != "a" || a.Target() != "one" || !a.Due().Equal(now) {
		t.Fatalf("fire lost its occurrence: %+v", a)
	}
	e, f, g := fire("e", "", 1), fire("f", "", 1), fire("g", "two", 2)
	input := []Fire{d, b, g, f, c, e, a}
	for _, tc := range []struct {
		name   string
		input  []Fire
		window time.Duration
		want   []Group
	}{
		{"same target and time window", input, 5 * time.Minute, []Group{{primary: a, members: []Fire{b, c}}, {primary: e}, {primary: f}, {primary: g}, {primary: d}}},
		{"zero window", []Fire{c, b, a}, 0, []Group{{primary: a, members: []Fire{b}}, {primary: c}}},
		{"no fires", nil, 5 * time.Minute, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := slices.Clone(tc.input)
			sameGroup := func(a, b Group) bool {
				return a.Primary() == b.Primary() && slices.Equal(a.Members(), b.Members())
			}
			if got := Coalesce(tc.input, tc.window); !slices.EqualFunc(got, tc.want, sameGroup) {
				t.Fatalf("groups = %+v, want %+v", got, tc.want)
			}
			if !slices.Equal(tc.input, before) {
				t.Fatal("coalescing mutated its input")
			}
		})
	}
}
