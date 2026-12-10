package duegroupsadapt_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/duegroups/duegroupsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func moment(t *testing.T, raw string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func read(due *time.Time, date string, now time.Time, loc *time.Location) (string, time.Time) {
	out := duegroupsadapt.Read(duegroupsadapt.Record{DueAt: due, DueDate: date, Now: now, Zone: loc})
	if out.NextBoundary == nil {
		return out.Group, time.Time{}
	}
	return out.Group, *out.NextBoundary
}

func TestDueGroupsAndNextBoundary(t *testing.T) {
	cases := []struct{ name, zone, now, due, date, group, next string }{
		{"none", "UTC", "2026-12-09T10:00:00Z", "", "", "none", ""},
		{"invalid all day", "UTC", "2026-12-09T10:00:00Z", "", "2026-02-30", "none", ""},
		{"overdue", "UTC", "2026-12-09T10:00:00Z", "2026-12-09T09:00:00Z", "", "overdue", ""},
		{"exact timed boundary", "UTC", "2026-12-09T10:00:00Z", "2026-12-09T10:00:00Z", "", "overdue", ""},
		{"today", "UTC", "2026-12-09T10:00:00Z", "2026-12-09T11:00:00Z", "", "today", "2026-12-09T11:00:00Z"},
		{"tomorrow", "UTC", "2026-12-09T10:00:00Z", "2026-12-10T11:00:00Z", "", "tomorrow", "2026-12-10T00:00:00Z"},
		{"this week", "UTC", "2026-12-09T10:00:00Z", "2026-12-11T11:00:00Z", "", "this_week", "2026-12-10T00:00:00Z"},
		{"later Monday enters tomorrow Sunday", "UTC", "2026-12-09T10:00:00Z", "", "2026-12-14", "later", "2026-12-13T00:00:00Z"},
		{"later enters next week", "UTC", "2026-12-09T10:00:00Z", "", "2026-12-16", "later", "2026-12-14T00:00:00Z"},
		{"Sunday tomorrow outranks next week", "UTC", "2026-12-13T12:00:00Z", "", "2026-12-14", "tomorrow", "2026-12-14T00:00:00Z"},
		{"all day remains today", "Asia/Tokyo", "2026-12-09T23:59:59.999999999+09:00", "", "2026-12-09", "today", "2026-12-10T00:00:00+09:00"},
		{"all day expires at next midnight", "Asia/Tokyo", "2026-12-10T00:00:00+09:00", "", "2026-12-09", "overdue", ""},
		{"owner zone crosses midnight", "Asia/Tokyo", "2026-12-09T10:00:00Z", "2026-12-09T20:00:00Z", "", "tomorrow", "2026-12-10T00:00:00+09:00"},
		{"same timestamps UTC", "UTC", "2026-12-09T10:00:00Z", "2026-12-09T20:00:00Z", "", "today", "2026-12-09T20:00:00Z"},
		{"year boundary", "Pacific/Kiritimati", "2026-12-31T09:00:00Z", "2027-01-01T00:00:00Z", "", "tomorrow", "2027-01-01T00:00:00+14:00"},
		{"timed wins over all day", "UTC", "2026-12-09T10:00:00Z", "2026-12-09T11:00:00Z", "2099-01-02", "today", "2026-12-09T11:00:00Z"},
		{"spring DST day is 23 hours", "America/New_York", "2027-03-14T00:00:00-05:00", "", "2027-03-14", "today", "2027-03-15T00:00:00-04:00"},
		{"fall DST day is 25 hours", "America/New_York", "2027-11-07T00:00:00-04:00", "", "2027-11-07", "today", "2027-11-08T00:00:00-05:00"},
		{"DST repeated hour uses instant", "America/New_York", "2027-11-07T01:45:00-04:00", "2027-11-07T01:30:00-05:00", "", "today", "2027-11-07T01:30:00-05:00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			now := moment(t, tc.now)
			var due *time.Time
			if tc.due != "" {
				at := moment(t, tc.due)
				due = &at
			}
			got, next := read(due, tc.date, now, loc)
			if got != tc.group {
				t.Fatalf("group=%s, want %s", got, tc.group)
			}
			want := time.Time{}
			if tc.next != "" {
				want = moment(t, tc.next)
			}
			if !next.Equal(want) {
				t.Fatalf("boundary=%s, want %s", next, want)
			}
			if !next.IsZero() {
				before, _ := read(due, tc.date, next.Add(-time.Nanosecond), loc)
				after, _ := read(due, tc.date, next, loc)
				if before != got || after == got {
					t.Fatalf("boundary did not change group: %s -> %s -> %s", got, before, after)
				}
			}
		})
	}
}

func TestEarliestAndNilZone(t *testing.T) {
	now := moment(t, "2026-12-09T10:00:00Z")
	group, next := read(nil, "2026-12-09", now, nil)
	if group != "today" || !next.Equal(moment(t, "2026-12-10T00:00:00Z")) {
		t.Fatalf("nil zone=%s,%s", group, next)
	}

	later, earlier := now.Add(time.Hour), now.Add(time.Minute)
	got := duegroupsadapt.Earliest(assistantwire.TodoDueRead{NextBoundary: &later}, assistantwire.TodoDueRead{NextBoundary: &earlier})
	if got.NextBoundary == nil || !got.NextBoundary.Equal(earlier) {
		t.Fatalf("earliest=%v", got.NextBoundary)
	}
	if duegroupsadapt.Earliest(assistantwire.TodoDueRead{}, assistantwire.TodoDueRead{}).NextBoundary != nil {
		t.Fatal("no transition should be omitted")
	}
}
