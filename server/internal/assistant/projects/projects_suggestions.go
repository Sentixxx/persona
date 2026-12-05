package projects

import (
	"cmp"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
)

func (c *Component) projectSuggestionAction(confirm bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		subject, err := c.projectSubject(r.PathValue("subject_kind"), r.PathValue("subject_id"))
		if err != nil {
			writeProjectInputError(w, "project.invalid_subject")
			return
		}
		var in struct {
			ProjectID assistantwire.ProjectID `json:"project_id"`
			UpdatedAt time.Time               `json:"updated_at"`
		}
		if err := decodeOptionalBody(w, r, &in, 4<<10); err != nil {
			writeProjectBodyError(w, err)
			return
		}
		ctx, store := r.Context(), c.projectStore()
		old, err := projectAssignmentOrEmpty(ctx, store, subject)
		if err != nil {
			c.writeProjectStoreError(w, err)
			return
		}
		if old.State != "suggested" || old.Source != "model" || old.Locked ||
			in.ProjectID != "" && in.ProjectID != old.ProjectID || !in.UpdatedAt.IsZero() && !in.UpdatedAt.Equal(old.UpdatedAt) {
			c.writeProjectStoreError(w, db.ErrProjectConflict)
			return
		}
		proposed := assistantwire.ProjectAssignment{Source: "model", State: "unassigned", UpdatedAt: time.Now().UTC()}
		filing := subject.Filing(proposed)
		if confirm {
			pass, err := c.projectRulePass(ctx, store)
			if err != nil {
				c.writeProjectStoreError(w, err)
				return
			}
			target := pass.activeModelProject(old.ProjectID)
			record, err := c.projectAttributes(ctx, store, subject)
			if err != nil {
				c.writeProjectStoreError(w, err)
				return
			}
			if target == nil || record == nil {
				c.writeProjectStoreError(w, db.ErrProjectConflict)
				return
			}
			rule, err := pass.evaluate(ctx, record.evaluableAttributes(), false)
			if err != nil {
				c.writeProjectStoreError(w, err)
				return
			}
			if rule.MatchedRule != nil {
				c.queueProjectSort(nil, false, true)
				c.writeProjectStoreError(w, db.ErrProjectConflict)
				return
			}
			proposed.Source, proposed.State, proposed.ProjectID, proposed.Confidence = "user", "assigned", old.ProjectID, 1
			revisions := make(map[assistantwire.ProjectID]int64, len(pass.projects))
			for _, p := range pass.projects {
				revisions[p.ID] = p.Revision
			}
			filing = subject.Filing(proposed).AtRulesetRevision(pass.set.Revision).AtProjectRevision(target.Revision).
				AtProjectCatalogRevision(db.ProjectCatalogRevision(revisions)).RespectProjectHoldOut()
		}
		actor := cmp.Or(r.Header.Get(assistantwire.DeviceIDHeader), "owner")
		saved, err := store.AssignProject(ctx, filing, actor, func(current *assistantwire.ProjectAssignment, next assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error) {
			if current == nil || !sameProjectDecision(*current, old) {
				return assistantwire.ProjectAssignmentChange{}, db.ErrProjectConflict
			}
			return projectadapt.Apply(current, next)
		})
		if err != nil || !saved.Changed {
			c.writeProjectStoreError(w, cmp.Or(err, db.ErrProjectConflict))
			return
		}
		if confirm && saved.Assignment.SubjectKind == "session" {
			c.syncProjectFiling(ctx, saved.Assignment)
		}
		c.host.BroadcastSessionTreeChanged(ctx)
		apierr.WriteJSON(w, saved.Assignment)
	}
}
