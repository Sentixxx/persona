package assistant

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func inboxSourceFilter(q url.Values) (db.InboxSourceFilter, error) {
	filter := db.InboxSourceFilter{Source: strings.TrimSpace(q.Get("source")), SourceLabel: strings.TrimSpace(q.Get("source_label"))}
	return filter, assistantwire.CheckInboxSourceLabel(q.Get("source_label"))
}

func (s *Service) inboxSourceRoutes() {
	s.handle("GET /api/v1/inbox/sources", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only full access may list Inbox sources"))
			return
		}
		if !s.inboxUp(w, r) {
			return
		}
		options, err := s.inboxSourceOptions(r.Context(), s.requestLang(r), r.URL.Query().Get("sources") == "all")
		if err != nil {
			s.logf("inbox: source options: %v", err)
			apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, errInboxUnavailable)
			return
		}
		apierr.WriteJSON(w, assistantwire.InboxSourceOptions{SourceOptions: options})
	})
}

func (s *Service) inboxSourceOptions(ctx context.Context, lang i18n.Lang, all bool) ([]assistantwire.InboxSourceChoice, error) {
	seen := make(map[db.InboxSourceLabel]assistantwire.InboxSourceChoice)
	names := map[string]string{}
	for _, option := range s.inboxConfig(ctx).SourceOptions {
		names[option.Source] = option.Name
	}
	add := func(source, label string) {
		if source == "" || assistantwire.CheckInboxSourceLabel(label) != nil {
			return
		}
		key := db.InboxSourceLabel{Source: source, Label: label}
		if _, ok := seen[key]; ok {
			return
		}
		option := assistantwire.InboxSourceChoice{Source: source, SourceLabel: label}
		switch {
		case label != "":
			option.Name = i18n.InboxSourceLabelName(lang, label)
		case source == inboxPostSource:
			option.Name = i18n.T(lang, "assistant-inbox_post.label")
		default:
			option.Name = names[source]
		}
		seen[key] = option
	}
	book := &s.inbox
	book.mu.Lock()
	cutoff := time.Now().Add(-inboxKeepDone)
	cut := book.listedDoneCut(cutoff, all)
	duplicates := book.larkDuplicates(cutoff, cut, all)
	for _, it := range book.items {
		if duplicates.hidden[it.ID] || it.MergedInto != "" || (!all && it.Connector != nil) {
			continue
		}
		if it.DoneAt == nil && !inboxShows(it, cutoff, cut, all) {
			continue
		}
		add(it.Source, "")
		add(it.Source, it.SourceLabel)
	}
	book.mu.Unlock()
	if st, ok := s.inboxDB().(inboxSourceStore); ok {
		labels, err := st.DoneInboxSources(ctx, all)
		if err != nil {
			return nil, err
		}
		for _, label := range labels {
			add(label.Source, "")
			add(label.Source, label.Label)
		}
	}
	return slices.SortedFunc(maps.Values(seen), assistantwire.CompareInboxSourceOptions), nil
}

// inboxStoredSources reports every built-in source the manager retains, not only the sources in the bounded list.
// Memory covers changes not saved yet; the store also covers completed history memory no longer holds. A failed store
// read makes the answer unknown, never an empty archive, so clients keep their previous source entries visible.
func (s *Service) inboxStoredSources(ctx context.Context) (assistantwire.InboxStoredSources, bool) {
	seen := map[string]bool{}
	b := &s.inbox
	b.mu.Lock()
	for _, it := range b.items {
		seen[it.Source] = true
	}
	b.mu.Unlock()
	if st := s.inboxDB(); st != nil {
		sources, err := st.StoredInboxSources(ctx)
		if err != nil {
			s.logf("inbox: stored sources: %v", err)
			return assistantwire.InboxStoredSources{}, false
		}
		for _, source := range sources {
			seen[source] = true
		}
	}
	var out assistantwire.InboxStoredSources
	for source := range seen {
		switch source {
		case "lark", "larkcli":
			out.Lark = true
		case "mail":
			out.Mail = true
		}
	}
	return out, true
}
