package sessionlist

import (
	"net/url"
	"testing"
	"time"
)

func TestSearchIncludeArchivedAndIsArchived(t *testing.T) {
	var idx Index
	t1 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 1, 11, 0, 0, 0, time.UTC)

	docFn := func(item Item) (SearchDocument, error) {
		title := item.SearchText
		return SearchDocument{
			ActiveAt:  item.UpdatedAt,
			Title:     title,
			Project:   item.Project,
			Cwd:       item.Project,
			Harness:   item.Provider,
			State:     item.State,
			AgentText: "body match keyword alpha",
		}, nil
	}

	idx.ReplaceOwned("m1", "mgr-a", []Item{
		{ID: `["m1","live"]`, Machine: "m1", Project: "/repo", State: "idle", Provider: "claude", UpdatedAt: t1, SearchText: "Deploy pipeline", Summary: "live", Full: "live"},
		{ID: `["m1","off"]`, Machine: "m1", Project: "/repo", State: "offline", Provider: "claude", UpdatedAt: t1, SearchText: "Deploy pipeline", Summary: "off", Full: "off"},
	})

	archived := []ArchivedItem{
		NewArchivedItem(Item{ID: `["m1","arch"]`, Machine: "m1", Project: "/repo", State: "offline", Provider: "claude", UpdatedAt: t2, SearchText: "Deploy pipeline", Summary: "arch", Full: "arch"}, "mgr-a"),
		NewArchivedItem(Item{ID: `["m2","other-mgr"]`, Machine: "m2", Project: "/repo", State: "offline", Provider: "claude", UpdatedAt: t2, SearchText: "Deploy pipeline", Summary: "other-mgr", Full: "other-mgr"}, "mgr-b"),
		NewArchivedItem(Item{ID: `["m1","private"]`, Machine: "m1", Project: "/repo", State: "offline", Provider: "claude", Private: true, UpdatedAt: t2, SearchText: "Deploy pipeline", Summary: "private", Full: "private"}, "mgr-a"),
	}

	// Parse validation for include_archived.
	opts, err := Parse(url.Values{"search": {"deploy"}, "include_archived": {"1"}})
	if err != nil || !opts.IncludeArchived {
		t.Fatalf("Parse include_archived=1: opts=%+v err=%v", opts, err)
	}
	if _, err := Parse(url.Values{"search": {"deploy"}, "include_archived": {"maybe"}}); err == nil {
		t.Fatal("expected invalid_query for include_archived=maybe")
	}

	// Without IncludeArchived, archived items are never included.
	ctx := &SearchContext{Document: docFn, ArchivedItems: archived, Now: t2}
	page, err := idx.Query(Options{Search: "deploy", Summary: true, Limit: 40, SearchContext: ctx})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("without include_archived: total=%d sessions=%v", page.Total, page.Sessions)
	}

	// With IncludeArchived, active live (105) > active offline (100) > archived (99), and manager/private filters hold.
	page, err = idx.Query(Options{Search: "deploy", Summary: true, Limit: 40, IncludeArchived: true, Manager: "mgr-a", NoPrivate: true, SearchContext: ctx})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || len(page.Sessions) != 3 {
		t.Fatalf("with include_archived: total=%d sessions=%v", page.Total, page.Sessions)
	}
	if page.Sessions[0] != "live" || page.Sessions[1] != "off" || page.Sessions[2] != "arch" {
		t.Fatalf("unexpected ranking order: %v", page.Sessions)
	}
	if sLive, sOff, sArch := page.SearchHits[`["m1","live"]`].Score, page.SearchHits[`["m1","off"]`].Score, page.SearchHits[`["m1","arch"]`].Score; !(sLive > sOff && sOff > sArch && sArch == 99) {
		t.Fatalf("unexpected scores: live=%d off=%d arch=%d", sLive, sOff, sArch)
	}

	// is:archived narrows results strictly to archived rows.
	onlyArchived, err := idx.Query(Options{Search: "is:archived deploy", Summary: true, Limit: 40, IncludeArchived: true, Manager: "mgr-a", NoPrivate: true, SearchContext: ctx})
	if err != nil {
		t.Fatal(err)
	}
	if onlyArchived.Total != 1 || onlyArchived.Sessions[0] != "arch" {
		t.Fatalf("is:archived: total=%d sessions=%v", onlyArchived.Total, onlyArchived.Sessions)
	}

	// Archived body matches still emit bounded evidence snippets.
	bodyHit, err := idx.Query(Options{Search: "is:archived keyword alpha", Summary: true, Limit: 40, IncludeArchived: true, Manager: "mgr-a", NoPrivate: true, SearchContext: ctx})
	if err != nil {
		t.Fatal(err)
	}
	if bodyHit.Total != 1 || bodyHit.SearchHits[`["m1","arch"]`].Evidence == nil {
		t.Fatalf("expected evidence snippet on archived body match: %+v", bodyHit.SearchHits)
	}
}
