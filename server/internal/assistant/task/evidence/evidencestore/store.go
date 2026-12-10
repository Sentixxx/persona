// Package evidencestore consumes existing Inbox provider facts and projects
// criterion freshness without introducing polling or changing the stored claims.
//
//persona:layer application
package evidencestore

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Install connects the pure proof policy to transaction-time acceptance.
func Install() { db.RegisterCriterionEvidencePolicy(Policy{}) }

// Reader is the optional provider observation read port.
type Reader interface {
	CriterionObservations(context.Context, []string) ([]db.CriterionObservation, error)
}

// Observations reads one fact snapshot for all requested tasks. A read failure must
// propagate; treating unavailable facts as fresh would permit unsafe acceptance.
func Observations(ctx context.Context, store any, ids []string) ([]db.CriterionObservation, error) {
	if r, ok := store.(Reader); ok {
		return r.CriterionObservations(ctx, ids)
	}
	return nil, nil
}

// Observe consumes facts already fetched by the built-in GitHub connector. The
// per-request observation timestamp survives replay. Extension claims are ignored.
func Observe(ctx context.Context, store any, round assistantwire.InboxRound) error {
	writer, ok := store.(interface {
		ObserveCriterionPR(context.Context, string, string, string, time.Time) error
	})
	if !ok {
		return nil
	}
	for _, source := range round.Sources {
		if source.Extension || source.ID != "github" {
			continue
		}
		for _, item := range source.Things {
			if item.ThreadState == "" || item.PRObservedAt == nil {
				continue
			}
			key, err := CanonicalPR(item.URL)
			if err != nil {
				continue
			}
			if err := writer.ObserveCriterionPR(ctx, key, item.ThreadState, string(item.PRHeadOID), *item.PRObservedAt); err != nil {
				return fmt.Errorf("criterion PR observation: %w", err)
			}
		}
	}
	return nil
}
