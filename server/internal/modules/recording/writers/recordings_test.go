package writers

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRecordingIdempotentAndOrdered(t *testing.T) {
	e := goldenEngine(t, nil)
	var indexed []string
	e.Index = func(kind, id, name string, _ Tagging, _ string, _ time.Time) {
		indexed = append(indexed, kind+"/"+id+" "+name)
	}
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, goldenZone)
	start := now.Add(-time.Hour)
	// Upper case is the same recording.
	for range 2 { // a replay changes nothing
		if st, err := e.PutRecording(strings.ToUpper(recID), recUpload(2, start, false, "第一段", "第二段"), now); err != nil || st.Status != RecordingStored {
			t.Fatalf("put: %v %v", st, err)
		}
	}
	if st, _ := e.PutRecording(recID, recUpload(1, start, false, "旧的"), now); st.Status != RecordingStale {
		t.Fatalf("an older revision: %v, want stale", st)
	}
	if ids := e.Store.IDs(KindRecording); len(ids) != 1 || ids[0] != recID {
		t.Fatalf("ids %v", ids)
	}
	if segs := e.Store.RecordingSegments(recID); len(segs) != 2 || segs[0].Text != "第一段" {
		t.Fatalf("segments %+v", segs)
	}
	if len(indexed) == 0 || !strings.HasPrefix(indexed[0], "recordings/"+recID+" 录音 2026-11-05 11:00") {
		t.Fatalf("indexed %v", indexed)
	}
	// a meeting recorded on the web or the desktop app
	computer := recUpload(3, start, false, "第一段")
	computer.Device = "computer"
	if st, err := e.PutRecording(recID, computer, now); err != nil || st.Status != RecordingStored {
		t.Fatalf("a computer's upload: %v %v", st, err)
	}
	for _, bad := range []struct {
		id string
		u  RecordingUpload
	}{
		{"not-a-uuid", recUpload(3, start, false)},
		{recID, recUpload(0, start, false)},
		{recID, recUpload(3, time.Time{}, false)},
		{recID, RecordingUpload{Revision: 3, StartedAt: start, Device: "tv"}},
	} {
		if _, err := e.PutRecording(bad.id, bad.u, now); !errors.Is(err, ErrBadRecording) {
			t.Errorf("%s %+v: %v, want ErrBadRecording", bad.id, bad.u, err)
		}
	}
}

func TestCleanUploadCalendarDoesNotMutateCaller(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, goldenZone)
	t.Run("success clones struct and attendees", func(t *testing.T) {
		origAttendees := []string{"  Ada  ", "", "Bo\tLi", "Ada"}
		origCal := &RecordingCalendar{
			Title:     "  Sprint   Review ",
			Location:  "  Room\t3 ",
			Attendees: origAttendees,
		}
		u := recUpload(1, now, false, "hello")
		u.Calendar = origCal
		if err := cleanUpload(&u); err != nil {
			t.Fatalf("cleanUpload: %v", err)
		}
		if u.Calendar == nil || u.Calendar == origCal {
			t.Fatalf("expected cloned Calendar pointer, got %p (orig %p)", u.Calendar, origCal)
		}
		if u.Calendar.Title != "Sprint Review" || u.Calendar.Location != "Room 3" || !slices.Equal(u.Calendar.Attendees, []string{"Ada", "Bo Li"}) {
			t.Fatalf("unexpected cleaned calendar: %+v", u.Calendar)
		}
		if origCal.Title != "  Sprint   Review " || origCal.Location != "  Room\t3 " {
			t.Fatalf("caller Calendar title/location mutated: %+v", origCal)
		}
		wantOrig := []string{"  Ada  ", "", "Bo\tLi", "Ada"}
		if !slices.Equal(origCal.Attendees, wantOrig) || !slices.Equal(origAttendees, wantOrig) {
			t.Fatalf("caller Attendees mutated: struct=%q slice=%q", origCal.Attendees, origAttendees)
		}
	})

	t.Run("blank calendar dropped without mutating caller", func(t *testing.T) {
		origAttendees := []string{"  ", "\t"}
		origCal := &RecordingCalendar{Title: "   ", Location: "\n", Attendees: origAttendees}
		u := recUpload(1, now, false, "hello")
		u.Calendar = origCal
		if err := cleanUpload(&u); err != nil {
			t.Fatalf("cleanUpload: %v", err)
		}
		if u.Calendar != nil {
			t.Fatalf("expected blank calendar to be dropped, got %+v", u.Calendar)
		}
		if origCal.Title != "   " || origCal.Location != "\n" || !slices.Equal(origCal.Attendees, []string{"  ", "\t"}) {
			t.Fatalf("caller Calendar mutated when dropped: %+v", origCal)
		}
	})

	t.Run("overlong attendee error does not mutate caller", func(t *testing.T) {
		overlong := strings.Repeat("a", maxCalendarName+1)
		origAttendees := []string{"  Ada  ", "", "  Bo  ", overlong}
		origCal := &RecordingCalendar{
			Title:     "  Weekly   Sync ",
			Location:  "  Hall   A ",
			Attendees: origAttendees,
		}
		u := recUpload(1, now, false, "hello")
		u.Calendar = origCal
		if err := cleanUpload(&u); !errors.Is(err, ErrBadRecording) {
			t.Fatalf("expected ErrBadRecording, got %v", err)
		}
		if origCal.Title != "  Weekly   Sync " || origCal.Location != "  Hall   A " {
			t.Fatalf("caller Calendar title/location mutated on error: %+v", origCal)
		}
		wantOrig := []string{"  Ada  ", "", "  Bo  ", overlong}
		if !slices.Equal(origCal.Attendees, wantOrig) || !slices.Equal(origAttendees, wantOrig) {
			t.Fatalf("caller Attendees mutated on error: struct=%q slice=%q", origCal.Attendees, origAttendees)
		}
	})

	t.Run("overlong location error does not mutate caller", func(t *testing.T) {
		overlong := "  " + strings.Repeat("b", maxCalendarTitle+1) + "  "
		origCal := &RecordingCalendar{
			Title:    "  Design   Review ",
			Location: overlong,
		}
		u := recUpload(1, now, false, "hello")
		u.Calendar = origCal
		if err := cleanUpload(&u); !errors.Is(err, ErrBadRecording) {
			t.Fatalf("expected ErrBadRecording, got %v", err)
		}
		if origCal.Title != "  Design   Review " || origCal.Location != overlong {
			t.Fatalf("caller Calendar mutated on overlong location error: %+v", origCal)
		}
	})
}
