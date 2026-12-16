package taskwatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MRReader reads one merge/pull request by its URL (the built-in code hosts).
type MRReader func(ctx context.Context, url string) (MRSnapshot, error)

// MRStatus watches one merge/pull request's state, CI and approval. A command provider whose hosts claim the URL's
// host reads it first (an internal platform plugs in this way, with no core change); otherwise Read does (GitHub, GitLab,
// a repository provider extension).
//
// Target: {"url": "<merge or pull request URL>"}. Condition.on (default ["any"]): any, state_changed, terminal,
// merged, closed, ci_changed, ci_finished, ci_failed, ci_passed, approval_changed, approved, changes_requested,
// head_changed.
type MRStatus struct {
	read     MRReader
	commands func() []CommandConfig
	run      CommandRunner
}

// NewMRStatus reads requests with read unless a command provider from commands claims the host; run executes the
// providers (nil: ExecRunner).
func NewMRStatus(read MRReader, commands func() []CommandConfig, run CommandRunner) MRStatus {
	return MRStatus{read: read, commands: commands, run: run}
}

// MRConditions are the change kinds an mr_status condition may name.
var MRConditions = []string{"any", "state_changed", "terminal", "merged", "closed", "ci_changed", "ci_finished",
	"ci_failed", "ci_passed", "approval_changed", "approved", "changes_requested", "head_changed"}

type mrTarget struct {
	URL string `json:"url"`
}

type mrCursor struct {
	Snapshot MRSnapshot `json:"snapshot"`
	At       time.Time  `json:"at"`
}

// Kind is mr_status.
func (MRStatus) Kind() string { return KindMRStatus }

// Normalize canonicalizes the request URL: a /pull/N or /merge_requests/N link, or any link on a host a command
// provider claims.
func (m MRStatus) Normalize(raw json.RawMessage, cond Condition) (json.RawMessage, string, error) {
	var t mrTarget
	if err := json.Unmarshal(raw, &t); err != nil {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, "", fmt.Errorf("target: %w", err)
		}
		t.URL = s
	}
	u, err := url.Parse(strings.TrimSpace(t.URL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return nil, "", errors.New("target.url: an http(s) merge or pull request link")
	}
	u.Host = strings.ToLower(u.Host)
	u.RawQuery, u.Fragment, u.RawFragment = "", "", ""
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	if !reviewPath(u.Path) && m.commandFor(u.Hostname()) == nil {
		return nil, "", errors.New("target.url: not a pull request (/pull/N) or merge request (/merge_requests/N) link, " +
			"and no configured watch provider claims its host")
	}
	for _, on := range cond.On {
		if !slices.Contains(MRConditions, on) {
			return nil, "", fmt.Errorf("condition.on %q: one of %s", on, strings.Join(MRConditions, ", "))
		}
	}
	if len(cond.ExcludeSenders) > 0 {
		return nil, "", errors.New("condition.exclude_senders applies to thread watches only")
	}
	t.URL = u.String()
	out, err := json.Marshal(t)
	return out, t.URL, err
}

func reviewPath(p string) bool {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	if len(parts) < 3 {
		return false
	}
	n, err := strconv.Atoi(parts[len(parts)-1])
	kind := parts[len(parts)-2]
	return err == nil && n > 0 && (kind == "pull" || kind == "merge_requests")
}

func (m MRStatus) commandFor(host string) *CommandConfig {
	if m.commands == nil {
		return nil
	}
	for _, c := range m.commands() {
		if serves(c, KindMRStatus) && claims(c, host) {
			return &c
		}
	}
	return nil
}

// Observe reads the request and diffs it with the last snapshot. The first read is the baseline.
func (m MRStatus) Observe(ctx context.Context, w Watch, now time.Time) (Observation, error) {
	var t mrTarget
	if err := json.Unmarshal(w.Target, &t); err != nil {
		return Observation{}, err
	}
	u, _ := url.Parse(t.URL)
	var snap MRSnapshot
	var err error
	if c := m.commandFor(u.Hostname()); c != nil {
		snap, err = m.readCommand(ctx, *c, w)
	} else if m.read != nil {
		snap, err = m.read(ctx, t.URL)
	} else {
		err = errors.New("no code host reads this request")
	}
	if err != nil {
		return Observation{}, err
	}
	snap = NormalizeSnapshot(snap)
	if snap.State == "" {
		return Observation{}, errors.New("the code host did not say the request's state")
	}
	cursor, err := json.Marshal(mrCursor{Snapshot: snap, At: now})
	if err != nil {
		return Observation{}, err
	}
	if len(w.Cursor) == 0 {
		return Observation{Cursor: cursor}, nil
	}
	var prev mrCursor
	if err := json.Unmarshal(w.Cursor, &prev); err != nil {
		return Observation{}, fmt.Errorf("cursor: %w", err)
	}
	changes := DiffSnapshots(prev.Snapshot, snap)
	if len(changes) == 0 || !MatchMR(w.Condition.On, changes) {
		return Observation{Cursor: cursor}, nil
	}
	parts := make([]string, 0, len(changes))
	for _, c := range changes {
		parts = append(parts, fmt.Sprintf("%s %s → %s", c.Field, cmpOr(c.From, "unknown"), cmpOr(c.To, "unknown")))
	}
	return Observation{Cursor: cursor, Event: &Event{
		Key:     KindMRStatus + ":" + t.URL + "@" + fingerprint(prev.Snapshot) + ">" + fingerprint(snap),
		Summary: fmt.Sprintf("The bound request %s changed: %s.", t.URL, strings.Join(parts, "; ")),
		Changes: changes,
	}}, nil
}

func (m MRStatus) readCommand(ctx context.Context, c CommandConfig, w Watch) (MRSnapshot, error) {
	resp, err := callCommand(ctx, c, m.run, CommandRequest{Version: CommandProtocolVersion, Op: "observe", Kind: KindMRStatus,
		Target: w.Target, Condition: w.Condition})
	if err != nil {
		return MRSnapshot{}, err
	}
	if resp.Snapshot == nil {
		return MRSnapshot{}, fmt.Errorf("watch provider %s answered no snapshot", c.Name)
	}
	return *resp.Snapshot, nil
}

// NormalizeSnapshot maps host vocabularies (GitHub check rollups, GitLab pipeline statuses) into MRSnapshot's.
func NormalizeSnapshot(s MRSnapshot) MRSnapshot {
	switch strings.ToLower(strings.TrimSpace(s.State)) {
	case "open", "opened", "locked", "draft":
		s.State = "open"
	case "merged":
		s.State = "merged"
	case "closed", "declined":
		s.State = "closed"
	case "":
	default:
		s.State = strings.ToLower(s.State)
	}
	switch strings.ToLower(strings.TrimSpace(s.CI)) {
	case "":
	case "none", "no_pipeline":
		s.CI = "none"
	case "created", "waiting_for_resource", "preparing", "pending", "scheduled", "queued", "waiting_for_callback":
		s.CI = "pending"
	case "running", "in_progress":
		s.CI = "running"
	case "success", "passed", "neutral":
		s.CI = "success"
	case "failed", "failure", "error", "timed_out":
		s.CI = "failed"
	case "canceled", "cancelled", "canceling":
		s.CI = "canceled"
	case "skipped":
		s.CI = "skipped"
	case "manual", "action_required":
		s.CI = "manual"
	default:
		s.CI = strings.ToLower(s.CI)
	}
	switch strings.ToLower(strings.TrimSpace(s.Review)) {
	case "":
	case "approved":
		s.Review = "approved"
	case "changes_requested", "rejected":
		s.Review = "changes_requested"
	case "pending", "required", "review_required", "unapproved":
		s.Review = "pending"
	case "none":
		s.Review = "none"
	default:
		s.Review = strings.ToLower(s.Review)
	}
	if s.Approvals < 0 {
		s.Approvals = -1
	}
	return s
}

// DiffSnapshots is what changed from a to b; a field unknown on either side is no change.
func DiffSnapshots(a, b MRSnapshot) []Change {
	var out []Change
	add := func(field, from, to string) {
		if from != "" && to != "" && from != to {
			out = append(out, Change{Field: field, From: from, To: to})
		}
	}
	add("state", a.State, b.State)
	add("ci", a.CI, b.CI)
	add("review", a.Review, b.Review)
	if a.Approvals >= 0 && b.Approvals >= 0 && a.Approvals != b.Approvals {
		out = append(out, Change{Field: "approvals", From: strconv.Itoa(a.Approvals), To: strconv.Itoa(b.Approvals)})
	}
	add("head", a.HeadSHA, b.HeadSHA)
	return out
}

// MatchMR reports whether changes satisfy any of the conditions (none means any).
func MatchMR(on []string, changes []Change) bool {
	if len(changes) == 0 {
		return false
	}
	if len(on) == 0 {
		on = []string{"any"}
	}
	to := map[string]string{}
	for _, c := range changes {
		to[c.Field] = c.To
	}
	_, ci := to["ci"]
	_, review := to["review"]
	_, approvals := to["approvals"]
	_, state := to["state"]
	_, head := to["head"]
	for _, cond := range on {
		switch cond {
		case "any":
			return true
		case "state_changed":
			if state {
				return true
			}
		case "terminal":
			if to["state"] == "merged" || to["state"] == "closed" {
				return true
			}
		case "merged", "closed":
			if to["state"] == cond {
				return true
			}
		case "ci_changed":
			if ci {
				return true
			}
		case "ci_finished":
			if slices.Contains([]string{"success", "failed", "canceled", "skipped"}, to["ci"]) {
				return true
			}
		case "ci_failed":
			if to["ci"] == "failed" {
				return true
			}
		case "ci_passed":
			if to["ci"] == "success" {
				return true
			}
		case "approval_changed":
			if review || approvals {
				return true
			}
		case "approved", "changes_requested":
			if to["review"] == cond {
				return true
			}
		case "head_changed":
			if head {
				return true
			}
		}
	}
	return false
}

func fingerprint(s MRSnapshot) string {
	raw, _ := json.Marshal(s)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:6])
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
