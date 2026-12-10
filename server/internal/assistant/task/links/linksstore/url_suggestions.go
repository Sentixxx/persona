package linksstore

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/db"
)

// URLMatchHostsSetting maps enterprise authorities to github or gitlab. It is
// optional; public hosts work without configuration and unknown hosts fail closed.
const URLMatchHostsSetting = "assistant.url_match_hosts"

// URLSuggestions separates confirmed choices from known, blocked associations.
// Its zero authorizes no new association.
type URLSuggestions struct {
	approved map[string]string
	blocked  map[[2]string]bool
}

// LegacyReferences preserves the pre-existing deterministic references for stores
// without governed links. Database-backed passes replace this with persisted decisions.
func LegacyReferences(refs map[string]string) URLSuggestions {
	approved := map[string]string{}
	for item, task := range refs {
		if task != "" {
			approved[item] = task
		}
	}
	return URLSuggestions{approved: approved}
}

func (s URLSuggestions) ForItem(item string) string    { return s.approved[item] }
func (s URLSuggestions) Blocks(task, item string) bool { return s.blocked[[2]string{task, item}] }

// InboxAutomation preserves unrelated legacy associations, but a governed row
// always wins: model rechecking cannot bypass URL suggestions or tombstones.
func InboxAutomation(ctx context.Context, st db.TaskLinkStore, task, item string) bool {
	row, err := st.Lookup(ctx, task, "inbox_item", item)
	if errors.Is(err, pgx.ErrNoRows) {
		return true
	}
	if err != nil {
		return false
	}
	allowed, err := (Policy{}).AllowsAutomation(row.State)
	return err == nil && allowed
}

// SuggestURLs persists exact matches through the existing transactional Decide
// policy. Proven repository references use the existing automatic forward source
// (confirmed, still obeying tombstones); additional URL-only matches stay suggested.
// It never updates Inbox pointers or emits wakes. Only a single confirmed
// match may be returned to the caller for its existing automation path; suggestions
// and tombstones never enter that result. Multiple confirmed owners are ambiguous.
func SuggestURLs(ctx context.Context, settings interface {
	Setting(context.Context, string, any) (bool, error)
}, st db.TaskLinkStore, tasks, items map[string][]string, legacy ...map[string]string) (URLSuggestions, error) {
	hosts := map[string]string{}
	if _, err := settings.Setting(ctx, URLMatchHostsSetting, &hosts); err != nil {
		return URLSuggestions{}, err
	}
	for host, provider := range hosts {
		if host != strings.ToLower(host) || strings.ContainsAny(host, "/@?# ") || provider != "github" && provider != "gitlab" {
			return URLSuggestions{}, fmt.Errorf("invalid URL matcher host configuration")
		}
	}
	pairs := projection.MatchInboxURLs(tasks, items, hosts)
	references := map[[2]string]bool{}
	for _, refs := range legacy {
		for item, task := range refs {
			if _, ok := tasks[task]; !ok || task == "" {
				continue
			}
			if _, ok := items[item]; !ok {
				continue
			}
			pair := [2]string{task, item}
			references[pair] = true
			if _, ok := pairs[pair]; !ok {
				pairs[pair] = ""
			}
		}
	}
	order := make([][2]string, 0, len(pairs))
	for pair := range pairs {
		order = append(order, pair)
	}
	slices.SortFunc(order, func(a, b [2]string) int {
		if n := strings.Compare(a[0], b[0]); n != 0 {
			return n
		}
		return strings.Compare(a[1], b[1])
	})
	approved, ambiguous := map[string]string{}, map[string]bool{}
	blocked := map[[2]string]bool{}
	for _, pair := range order {
		at := time.Now().UTC()
		source := "url"
		if references[pair] {
			source = "forward"
		}
		link := db.TaskLinkRow{
			ID: "link_" + rand.Text(), TaskID: pair[0], Kind: "inbox_item", ExternalRef: pair[1],
			TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkReference(), SourceKind: source, Confidence: "high", URL: pairs[pair]},
			CreatedAt:          at, UpdatedAt: at,
		}
		var err error
		if references[pair] {
			_, err = st.UpsertLink(ctx, link)
		} else {
			_, err = st.CreateLink(ctx, link)
		}
		if errors.Is(err, db.ErrTaskLinkTombstone) {
			blocked[pair] = true
			continue
		}
		if err != nil && !errors.Is(err, db.ErrTaskLinkExists) {
			return URLSuggestions{}, err
		}
		allowed, err := st.AllowsAutomation(ctx, pair[0], "inbox_item", pair[1])
		if err != nil {
			return URLSuggestions{}, err
		}
		blocked[pair] = !allowed
		if allowed {
			ambiguous[pair[1]] = ambiguous[pair[1]] || approved[pair[1]] != "" && approved[pair[1]] != pair[0]
			approved[pair[1]] = pair[0]
		}
	}
	for item := range ambiguous {
		if ambiguous[item] {
			delete(approved, item)
		}
	}
	return URLSuggestions{approved: approved, blocked: blocked}, nil
}
