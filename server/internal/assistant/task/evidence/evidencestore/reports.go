package evidencestore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Convert owns the converted slice; callers use it at legacy contract boundaries.
func Convert[T, U any](in []T, convert func(T) U) []U {
	out := make([]U, 0, len(in))
	for _, r := range in {
		out = append(out, convert(r))
	}
	return out
}

// CleanReports keeps the existing numbered-report limits and artifact admission.
func CleanReports(reports []db.CriterionReport, texts []string) ([]db.CriterionReport, error) {
	out := make([]db.CriterionReport, 0, len(reports))
	seen := map[int]bool{}
	for _, r := range reports {
		if err := ReportError(r.Number, len(texts), r.State, r.Evidence); err != nil {
			return nil, err
		}
		if seen[r.Number] {
			return nil, fmt.Errorf("criteria: number %d appears twice", r.Number)
		}
		seen[r.Number] = true
		r.Evidence = textfmt.Clip(strings.TrimSpace(r.Evidence), 600)
		var err error
		r.Artifacts, err = CleanArtifacts(r.Artifacts)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// ApplyReports preserves stable IDs and claims omitted by a report. The host
// serializes the task/contract check before calling this pure update.
func ApplyReports(texts []string, criteria []db.TodoCriterion, reports []db.CriterionReport, at time.Time, by string) ([]db.TodoCriterion, bool) {
	out := db.AlignTodoCriteria(texts, criteria)
	moved := false
	for _, r := range reports {
		c := &out[r.Number-1]
		if c.State != r.State || c.Evidence != r.Evidence {
			moved = true
		}
		c.State, c.Evidence, c.At, c.By = r.State, r.Evidence, &at, by
		if r.Artifacts != nil {
			c.Artifacts = slices.Clone(r.Artifacts)
		}
	}
	return out, moved
}

// ReadCriteria adds freshness without changing legacy state/evidence fields.
func ReadCriteria(ctx context.Context, store any, id string, criteria []db.TodoCriterion) ([]db.TodoCriterion, error) {
	facts, err := Observations(ctx, store, []string{id})
	if err != nil {
		return nil, err
	}
	return ProjectTask(id, criteria, facts), nil
}

// CleanDoneWhen preserves the established text normalization and six-entry limit.
func CleanDoneWhen(list []string) []string {
	out := []string{}
	for _, c := range list {
		c = textfmt.Clip(textfmt.OneLine(c), 200)
		if c != "" && !slices.Contains(out, c) && len(out) < 6 {
			out = append(out, c)
		}
	}
	return out
}
