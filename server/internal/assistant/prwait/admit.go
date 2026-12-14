// Package prwait holds deterministic admission rules for waits bound to a pull request. It never reads the store:
// the Service supplies PR facts (or a fetcher) and decides how to present a refusal/warning.
//
//persona:layer library
package prwait

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var githubPRURL = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]*)\b`)

// Status is the provider fact subset the admission rule needs.
type Status struct {
	State string // "open", "closed", "merged" (forge-normalized)
	Draft bool
}

// Fetch reads one PR's status. The assistant root adapts its richer forge result.
type Fetch func(ctx context.Context, repo string, number int) (Status, error)

// Binding is the minimal evidence shape the rule needs.
type Binding struct {
	URL     string
	Kind    string // "external_event" or "merge_review"
	PREvent string
	Watch   bool
}

// Fact is the subset of PR status needed to decide whether a requested wait can ever end.
type Fact struct {
	State     string
	Draft     bool
	Merged    bool
	Available bool
}

// ReviewEvent reports whether the wait expects a review/approval outcome rather than a terminal state.
func ReviewEvent(kind, event string) bool {
	return kind == "merge_review" || event == "terminal_or_review"
}

// Decision is the admission verdict. Refuse is non-empty when registration must be rejected; Warn is non-fatal
// advisory text the receipt should surface.
type Decision struct {
	Refuse string
	Warn   string
}

// Admit evaluates a brand-new PR-bound wait against its current facts. Unknown facts never refuse: the existing
// observation chain revalidates after registration and a provider outage must not block a legitimate wait. Reparks
// of an existing park are gated by the caller and do not reach this rule, because the sweep fence owns captured
// terminal facts there.
func Admit(f Fact, kind, event string) Decision {
	if !f.Available {
		return Decision{}
	}
	review := ReviewEvent(kind, event)
	if f.State == "closed" && !f.Merged {
		return Decision{Refuse: "This pull request is closed without merging, so the requested event can no longer occur. " +
			"Follow the successor pull request, abandon the dependency, or close the task."}
	}
	if f.State == "merged" {
		return Decision{Refuse: "This pull request is already merged; the waited-for event has already happened. Close the task or update the wait."}
	}
	if f.Draft && review {
		return Decision{Refuse: "This pull request is still a draft and draft pull requests are not reviewed or merged. " +
			"Mark it ready for review first, then register the review wait."}
	}
	if f.Draft {
		return Decision{Warn: "This pull request is still a draft: it cannot be reviewed or merged until it is marked ready for review."}
	}
	return Decision{}
}

// ParseGitHubPR splits a canonical github.com pull URL into repo and number.
func ParseGitHubPR(raw string) (repo string, number int, ok bool) {
	m := githubPRURL.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", 0, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil {
		return "", 0, false
	}
	return m[1], n, true
}

// Check fetches the PR once (bounded) and returns the decision. A fetch error yields an empty decision so the
// caller defers to the polling observer rather than rejecting on a provider outage.
func Check(ctx context.Context, b Binding, fetch Fetch) Decision {
	if b.Watch || b.Kind != "external_event" && b.Kind != "merge_review" || fetch == nil {
		return Decision{}
	}
	repo, n, ok := ParseGitHubPR(b.URL)
	if !ok {
		return Decision{}
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	st, err := fetch(cctx, repo, n)
	if err != nil {
		return Decision{}
	}
	return Admit(Fact{State: st.State, Draft: st.Draft, Merged: st.State == "merged", Available: true}, b.Kind, b.PREvent)
}

// RefusalError turns a Decision refusal into an error, or nil when admitted.
func RefusalError(d Decision) error {
	if d.Refuse == "" {
		return nil
	}
	return errors.New(d.Refuse)
}
