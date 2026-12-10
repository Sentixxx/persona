package db

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// CriterionArtifact is a caller's claim, never a provider observation. HeadOID
// pins PR/commit/run evidence; URL identifies the artifact (a path for files).
type CriterionArtifact struct {
	Kind    string `json:"kind"`
	URL     string `json:"url"`
	HeadOID string `json:"head_oid,omitempty"`
}

// CriterionObservation is a provider fact kept apart from the caller's ledger.
type CriterionObservation struct {
	TodoID           string
	CriterionID      string
	ArtifactKey      string
	State            string
	HeadOID          string
	ObservedAt       time.Time
	VersionChangedAt time.Time
	StateChangedAt   time.Time
}

// CriterionEvidencePolicy is the manager's pure evidence policy. Persistence
// serializes claims, observations and acceptance on the parent to-do row.
type CriterionEvidencePolicy interface {
	Check([]TodoCriterion, []CriterionObservation) error
	CanObserve(CriterionObservation, CriterionObservation) bool
}

var criterionPolicy atomic.Pointer[CriterionEvidencePolicy]

// RegisterCriterionEvidencePolicy installs the manager policy before serving reviews.
func RegisterCriterionEvidencePolicy(p CriterionEvidencePolicy) { criterionPolicy.Store(&p) }

func criterionID(text string) string {
	sum := md5.Sum([]byte(text))
	return "crit_" + hex.EncodeToString(sum[:])
}

func alignCriteria(texts []string, prior []TodoCriterion) []TodoCriterion {
	used := make([]bool, len(prior))
	matched := make([]int, len(texts))
	for i := range matched {
		matched[i] = -1
	}
	// Exact text wins first so a reorder never steals another entry's identity.
	for i, text := range texts {
		for j, c := range prior {
			if !used[j] && c.Criterion == text {
				matched[i] = j
				used[j] = true
				break
			}
		}
	}
	// An in-place text edit retains identity but clears proof of the old contract.
	for i := range texts {
		if matched[i] < 0 && i < len(prior) && !used[i] {
			matched[i] = i
			used[i] = true
		}
	}
	out := make([]TodoCriterion, 0, len(texts))
	ids := map[string]bool{}
	for i, text := range texts {
		c := TodoCriterion{Criterion: text, State: "pending"}
		if j := matched[i]; j >= 0 {
			c = prior[j]
			if c.ID == "" {
				c.ID = criterionID(c.Criterion)
			}
			if c.Criterion != text {
				c = TodoCriterion{ID: c.ID, Criterion: text, State: "pending"}
			}
		}
		if c.ID == "" {
			c.ID = criterionID(text)
		}
		if ids[c.ID] {
			c.ID = criterionID(fmt.Sprintf("%s:%d", text, i))
		}
		ids[c.ID] = true
		if c.State != "met" && c.State != "not_met" {
			c.State = "pending"
		}
		c.Artifacts = slices.Clone(c.Artifacts)
		c.EffectiveState = ""
		c.ProofStatus = ""
		if c.At != nil {
			at := *c.At
			c.At = &at
		}
		out = append(out, c)
	}
	return out
}

// CriterionObservations returns facts without modifying the legacy criterion fields.
func (d *DB) CriterionObservations(ctx context.Context, ids []string) ([]CriterionObservation, error) {
	return criterionObservations(ctx, d.pool, ids)
}
func criterionObservations(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, ids []string) ([]CriterionObservation, error) {
	rows, err := q.Query(ctx, `SELECT todo_id,criterion_id,artifact_key,observed_state,head_oid,observed_at,version_changed_at,state_changed_at FROM criterion_observations WHERE todo_id=ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CriterionObservation
	for rows.Next() {
		var r CriterionObservation
		if err := rows.Scan(&r.TodoID, &r.CriterionID, &r.ArtifactKey, &r.State, &r.HeadOID, &r.ObservedAt, &r.VersionChangedAt, &r.StateChangedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ObserveCriterionPR records a fact only for currently attached PR claims. Old
// rounds cannot roll facts backwards. No network operation is performed here.
func (d *DB) ObserveCriterionPR(ctx context.Context, key, state, head string, at time.Time) error {
	p := criterionPolicy.Load()
	if p == nil {
		return fmt.Errorf("criterion evidence policy is not installed")
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT t.id,s.criteria FROM todos t JOIN todo_supervision s ON s.todo_id=t.id WHERE t.done_at IS NULL AND EXISTS (SELECT 1 FROM jsonb_array_elements(s.criteria) c, jsonb_array_elements(COALESCE(c->'artifacts','[]'::jsonb)) a WHERE a->>'kind'='pr' AND a->>'url'=$1) ORDER BY t.id FOR UPDATE OF t`, key)
		if err != nil {
			return err
		}
		type task struct {
			id       string
			criteria []TodoCriterion
		}
		var tasks []task
		for rows.Next() {
			var t task
			var raw []byte
			if err := rows.Scan(&t.id, &raw); err != nil {
				rows.Close()
				return err
			}
			if err := json.Unmarshal(raw, &t.criteria); err != nil {
				rows.Close()
				return err
			}
			tasks = append(tasks, t)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, t := range tasks {
			for _, c := range t.criteria {
				for _, a := range c.Artifacts {
					if a.Kind != "pr" || a.URL != key {
						continue
					}
					next := CriterionObservation{TodoID: t.id, CriterionID: c.ID, ArtifactKey: key, State: state, HeadOID: head, ObservedAt: at, VersionChangedAt: time.Unix(0, 0).UTC()}
					var old CriterionObservation
					err := tx.QueryRow(ctx, `SELECT observed_state,head_oid,observed_at,version_changed_at FROM criterion_observations WHERE todo_id=$1 AND criterion_id=$2 AND artifact_key=$3`, t.id, c.ID, key).Scan(&old.State, &old.HeadOID, &old.ObservedAt, &old.VersionChangedAt)
					if err != nil && err != pgx.ErrNoRows {
						return err
					}
					if err == nil {
						if !(*p).CanObserve(old, next) {
							continue
						}
						if old.HeadOID == head {
							next.VersionChangedAt = old.VersionChangedAt
						} else {
							next.VersionChangedAt = at
						}
					}
					_, err = tx.Exec(ctx, `INSERT INTO criterion_observations(todo_id,criterion_id,artifact_key,observed_state,head_oid,observed_at,version_changed_at) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(todo_id,criterion_id,artifact_key) DO UPDATE SET observed_state=EXCLUDED.observed_state,head_oid=EXCLUDED.head_oid,observed_at=EXCLUDED.observed_at,version_changed_at=EXCLUDED.version_changed_at`, t.id, c.ID, key, state, head, at, next.VersionChangedAt)
					if err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}
func checkCriterionAcceptanceTx(ctx context.Context, tx pgx.Tx, id string, ledger *TodoSupervisionRow) error {
	var stored TodoSupervisionRow
	var raw, when []byte
	if err := tx.QueryRow(ctx, `SELECT done_when,criteria FROM todo_supervision WHERE todo_id=$1`, id).Scan(&when, &raw); err != nil {
		if err == pgx.ErrNoRows && ledger == nil {
			return nil
		}
		if err != pgx.ErrNoRows {
			return err
		}
		when, raw = []byte("[]"), []byte("[]")
	}
	if err := json.Unmarshal(when, &stored.DoneWhen); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &stored.Criteria); err != nil {
		return err
	}
	criteria := AlignTodoCriteria(stored.DoneWhen, stored.Criteria)
	if ledger != nil {
		criteria = AlignTodoCriteria(ledger.DoneWhen, ledger.Criteria)
	}
	// Every entry in done_when is required. Legacy written proof retains its
	// existing review contract; artifact-backed entries additionally need freshness.
	hasArtifacts := slices.ContainsFunc(criteria, func(c TodoCriterion) bool { return len(c.Artifacts) > 0 })
	if !hasArtifacts {
		return nil
	}
	p := criterionPolicy.Load()
	if p == nil {
		return fmt.Errorf("criterion evidence policy is not installed")
	}
	observations, err := criterionObservations(ctx, tx, []string{id})
	if err != nil {
		return err
	}
	return (*p).Check(criteria, observations)
}

// CriterionCheck is a reviewer's written proof plus optional typed claims.
type CriterionCheck struct {
	Artifacts []CriterionArtifact `json:"artifacts,omitempty"`
	Criterion string              `json:"criterion"`
	Met       bool                `json:"met"`
	Evidence  string              `json:"evidence,omitempty"`
}

// CriterionReport addresses one current criterion by the position seen by an Agent.
type CriterionReport struct {
	Number    int                 `json:"number"`
	State     string              `json:"state"`
	Evidence  string              `json:"evidence"`
	Artifacts []CriterionArtifact `json:"artifacts,omitempty"`
}
