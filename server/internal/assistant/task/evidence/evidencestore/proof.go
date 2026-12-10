package evidencestore

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidenceadapt"
	"github.com/nwverse/persona/server/internal/db"
)

// Policy adapts stored criteria and provider facts to the pure evidence rules.
type Policy struct{}

// CanObserve enforces monotonic time and terminal merge independently of claims.
func (Policy) CanObserve(old, next db.CriterionObservation) bool {
	return evidenceadapt.Observe(evidenceadapt.Record{State: old.State, NextState: next.State, ObservedAt: old.ObservedAt, NextAt: next.ObservedAt}).Allowed
}

// CanonicalPR strips URL noise, normalizes GitHub repository casing, and requires
// the pull-request shape. Enterprise hosts are retained, never fetched here.
func CanonicalPR(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", fmt.Errorf("PR artifact needs an https pull-request URL")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "pull" {
		return "", fmt.Errorf("PR artifact needs /owner/repository/pull/number")
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil || n <= 0 {
		return "", fmt.Errorf("invalid PR number")
	}
	u.Host = strings.ToLower(u.Host)
	if u.Hostname() == "github.com" {
		parts[0] = strings.ToLower(parts[0])
		parts[1] = strings.ToLower(parts[1])
	}
	u.Path = "/" + strings.Join(parts, "/")
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// CleanArtifacts validates caller claims. Observation fields do not exist in the
// contract, so they cannot overwrite provider facts.
func CleanArtifacts(in []db.CriterionArtifact) ([]db.CriterionArtifact, error) {
	if in == nil {
		return nil, nil
	}
	if len(in) > 12 {
		return nil, fmt.Errorf("at most 12 artifacts per criterion")
	}
	out := make([]db.CriterionArtifact, 0, len(in))
	for _, a := range in {
		a.URL = strings.TrimSpace(a.URL)
		a.HeadOID = strings.TrimSpace(a.HeadOID)
		if a.URL == "" || len(a.URL) > 2048 || len(a.HeadOID) > 128 {
			return nil, fmt.Errorf("artifact needs a location and a bounded version")
		}
		switch a.Kind {
		case "pr":
			var err error
			a.URL, err = CanonicalPR(a.URL)
			if err != nil {
				return nil, err
			}
		case "commit", "run", "url":
			u, err := url.Parse(a.URL)
			if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
				return nil, fmt.Errorf("%s artifact needs an https URL", a.Kind)
			}
		case "file":
		default:
			return nil, fmt.Errorf("unknown criterion artifact kind %q", a.Kind)
		}
		out = append(out, a)
	}
	return out, nil
}

// Project computes optional freshness without modifying any legacy wire field.
func ProjectCriteria(criteria []db.TodoCriterion, observations []db.CriterionObservation) []db.TodoCriterion {
	out := make([]db.TodoCriterion, len(criteria))
	copy(out, criteria)
	for i, c := range out {
		if len(c.Artifacts) == 0 {
			continue
		}
		status := "fresh"
		if c.At == nil || c.Evidence == "" {
			status = "missing"
		}
		for _, a := range c.Artifacts {
			if _, err := CleanArtifacts([]db.CriterionArtifact{a}); err != nil {
				status = "missing"
				break
			}
			if a.Kind != "pr" {
				continue
			}
			key, err := CanonicalPR(a.URL)
			if err != nil {
				status = "missing"
				break
			}
			found := false
			for _, o := range observations {
				if o.CriterionID != c.ID || o.ArtifactKey != key {
					continue
				}
				found = true
				if c.At == nil {
					status = "missing"
					break
				}
				result := evidenceadapt.Compare(evidenceadapt.Record{Version: a.HeadOID, Head: o.HeadOID, State: o.State, ProofAt: *c.At, ChangedAt: o.VersionChangedAt})
				if result.Freshness == "missing" || result.Freshness == "stale" && status != "missing" {
					status = result.Freshness
				}
				break
			}
			if !found {
				status = "missing"
			}
		}
		out[i].ProofStatus = status
		out[i].EffectiveState = c.State
		if status != "fresh" && c.State == "met" {
			out[i].EffectiveState = "pending"
		}
	}
	return out
}

// Check refuses stale/missing typed proof even for model-led acceptance. Prose
// criteria continue to use the existing complete-review contract.
func (Policy) Check(criteria []db.TodoCriterion, observations []db.CriterionObservation) error {
	for _, c := range ProjectCriteria(criteria, observations) {
		if len(c.Artifacts) > 0 && c.State != "met" {
			return fmt.Errorf("accepted: criterion %q (%s) is %s; current met proof is required", c.Criterion, c.ID, c.State)
		}
		if len(c.Artifacts) > 0 && c.ProofStatus != "fresh" {
			return fmt.Errorf("accepted: criterion %q (%s) has %s proof; refresh its evidence before accepting", c.Criterion, c.ID, c.ProofStatus)
		}
	}
	return nil
}

// Select resolves an exact text, stable ID/prefix, or one-based #index. A text
// prefix is accepted only when unique; ambiguous selectors never pick a row.
func Select(criteria []db.TodoCriterion, selector string) (int, error) {
	selector = strings.TrimSpace(selector)
	for i, c := range criteria {
		if selector == c.ID {
			return i, nil
		}
	}
	exact := -1
	for i, c := range criteria {
		if strings.Join(strings.Fields(selector), " ") == strings.Join(strings.Fields(c.Criterion), " ") {
			if exact >= 0 {
				return -1, fmt.Errorf("ambiguous criterion selector %q", selector)
			}
			exact = i
		}
	}
	if exact >= 0 {
		return exact, nil
	}
	if strings.HasPrefix(selector, "#") {
		n, err := strconv.Atoi(strings.TrimPrefix(selector, "#"))
		if err == nil && n > 0 && n <= len(criteria) {
			return n - 1, nil
		}
	}
	index := -1
	if selector != "" {
		for i, c := range criteria {
			if strings.HasPrefix(c.ID, selector) || strings.HasPrefix(strings.ToLower(c.Criterion), strings.ToLower(selector)) {
				if index >= 0 {
					return -1, fmt.Errorf("ambiguous criterion selector %q", selector)
				}
				index = i
			}
		}
	}
	if index < 0 {
		return -1, fmt.Errorf("unknown criterion selector %q", selector)
	}
	return index, nil
}

// CompleteReview keeps the existing review contract for written proof.
func CompleteReview(texts []string, checks []db.CriterionCheck) error {
	if len(texts) == 0 {
		return nil
	}
	matched := make([]bool, len(texts))
	for i, c := range checks {
		at := -1
		for j, text := range texts {
			if strings.Join(strings.Fields(c.Criterion), " ") == strings.Join(strings.Fields(text), " ") {
				if at >= 0 {
					return fmt.Errorf("accepted: check %d criterion %q matches more than one current done_when entry; nothing was written", i+1, c.Criterion)
				}
				at = j
			}
		}
		if at < 0 {
			return fmt.Errorf("accepted: check %d names unknown current done_when %q; nothing was written", i+1, c.Criterion)
		}
		if matched[at] {
			return fmt.Errorf("accepted: current done_when %q has duplicate checks; nothing was written", texts[at])
		}
		if !c.Met {
			return fmt.Errorf("accepted: current done_when %q is not met; use rework for what is missing; nothing was written", texts[at])
		}
		if strings.TrimSpace(c.Evidence) == "" {
			return fmt.Errorf("accepted: current done_when %q needs non-empty evidence; nothing was written", texts[at])
		}
		matched[at] = true
	}
	for i, text := range texts {
		if !matched[i] {
			return fmt.Errorf("accepted: current done_when %q has no check; supply exactly one met check with non-empty evidence for every criterion; nothing was written", text)
		}
	}
	return nil
}

// ProjectTask isolates facts from other tasks even when their criterion IDs match.
func ProjectTask(id string, criteria []db.TodoCriterion, observations []db.CriterionObservation) []db.TodoCriterion {
	facts := make([]db.CriterionObservation, 0, len(observations))
	for _, o := range observations {
		if o.TodoID == id {
			facts = append(facts, o)
		}
	}
	return ProjectCriteria(criteria, facts)
}

// ReportError validates one legacy numbered report; the caller detects duplicates.
func ReportError(number, count int, state, evidence string) error {
	if number < 1 || number > count {
		return fmt.Errorf("criteria: number must be between 1 and %d", count)
	}
	if state != "pending" && state != "met" && state != "not_met" {
		return fmt.Errorf("criteria: state must be pending, met or not_met")
	}
	if state != "pending" && strings.TrimSpace(evidence) == "" {
		return fmt.Errorf("criteria: number %d needs evidence", number)
	}
	return nil
}

// ModelLedReview retains the existing relaxed written-proof contract.
func ModelLedReview(texts []string, note string, checks []db.CriterionCheck) error {
	if len(texts) == 0 || strings.TrimSpace(note) != "" {
		return nil
	}
	for _, c := range checks {
		if strings.TrimSpace(c.Evidence) != "" {
			return nil
		}
	}
	return fmt.Errorf("accepted: provide a non-empty note or at least one check with evidence; nothing was written")
}

// ApplyChecks changes only checked entries, preserving stable identity and claims
// omitted by the reviewer. Unknown legacy checks remain in review history only.
func ApplyChecks(texts []string, criteria []db.TodoCriterion, checks []db.CriterionCheck, at time.Time, by string) []db.TodoCriterion {
	out := db.AlignTodoCriteria(texts, criteria)
	for _, check := range checks {
		for i, text := range texts {
			if strings.Join(strings.Fields(check.Criterion), " ") != strings.Join(strings.Fields(text), " ") {
				continue
			}
			c := &out[i]
			c.State = "not_met"
			if check.Met {
				c.State = "met"
			}
			c.Evidence, c.At, c.By = check.Evidence, &at, by
			if check.Artifacts != nil {
				c.Artifacts = append([]db.CriterionArtifact{}, check.Artifacts...)
			}
			break
		}
	}
	return out
}

// CheckReview is a preflight only; persistence repeats it under the task lock.
func CheckReview(ctx context.Context, store any, id string, texts []string, criteria []db.TodoCriterion, checks []db.CriterionCheck, at time.Time) error {
	facts, err := Observations(ctx, store, []string{id})
	if err != nil {
		return err
	}
	return (Policy{}).Check(ApplyChecks(texts, criteria, checks, at, "supervisor"), facts)
}

// NormalizeChecks shares selector admission between ordinary and task-leader
// reviews. Unknown legacy text stays in history, but reserved/ambiguous selectors
// are refused rather than being attached to an arbitrary criterion.
func NormalizeChecks(criteria []db.TodoCriterion, checks []db.CriterionCheck) ([]db.CriterionCheck, error) {
	out := append([]db.CriterionCheck(nil), checks...)
	for i := range out {
		c := &out[i]
		if len(criteria) > 0 {
			index, err := Select(criteria, c.Criterion)
			if err == nil {
				c.Criterion = criteria[index].Criterion
			} else if strings.HasPrefix(c.Criterion, "crit_") || strings.HasPrefix(c.Criterion, "#") || strings.Contains(err.Error(), "ambiguous") {
				return nil, err
			}
		}
		var err error
		c.Artifacts, err = CleanArtifacts(c.Artifacts)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
