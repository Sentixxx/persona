package sessionlist

import (
	"net/url"
	"testing"
	"time"
)

func TestAgentIntroducedFilterAndCounts(t *testing.T) {
	idx := &Index{}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	idx.Replace("m1", []Item{
		{ID: "m1/u1", Machine: "m1", State: "unread", UpdatedAt: now, Summary: "u1", Full: "u1"},
		{ID: "m1/a1", Machine: "m1", State: "unread", AgentIntroduced: true, UpdatedAt: now.Add(-time.Minute), Summary: "a1", Full: "a1"},
		{ID: "m1/a2", Machine: "m1", State: "needs_you", AgentIntroduced: true, UpdatedAt: now.Add(-2 * time.Minute), Summary: "a2", Full: "a2"},
	})
	opts, err := Parse(url.Values{"roots": {"1"}, "state": {"unread"}, "agent_introduced": {"0"}})
	if err != nil {
		t.Fatal(err)
	}
	if page, err := idx.Query(opts); err != nil || page.Total != 1 || len(page.Sessions) != 1 || page.Sessions[0] != "u1" {
		t.Fatalf("query: err=%v page=%+v", err, page)
	}
	if c, err := idx.Counts(Options{Roots: true}); err != nil || c.State["unread"] != 2 || c.AgentIntroducedUnread != 1 || c.State["needs_you"] != 1 {
		t.Fatalf("counts: err=%v c=%+v", err, c)
	}
}
