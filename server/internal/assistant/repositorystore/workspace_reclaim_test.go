package repositorystore

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestWorkspaceReclaimLeaseNanosecondBoundary(t *testing.T) {
	store := backendDB(t)
	ctx := t.Context()
	const operation = "op_lease"
	backendPlan(t, store, operation, nil)
	record, err := store.BeginTaskWorkspace(ctx, "backend", operation, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	record.State, record.NodeOperationID = "failed", operation
	if _, err := store.SaveTaskWorkspaceResult(ctx, "backend", operation, record.Revision, *record); err != nil {
		t.Fatal(err)
	}
	closed := time.Now().UTC().Truncate(time.Microsecond)
	window := taskworkspace.ReclaimWindow{Setting: taskworkspace.RetentionSetting{Since: closed.Add(-time.Hour), Override: "immediate"}, Cutoff: closed}
	if err := store.PutSetting(ctx, taskworkspace.RetentionSettingKey, window.Setting); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTodo(ctx, "backend", nil, nil, new(true), closed); err != nil {
		t.Fatal(err)
	}
	candidates, err := store.ReclaimCandidates(ctx, "assistant", window)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("candidates: %v, %v", candidates, err)
	}
	for _, fraction := range []time.Duration{123 * time.Nanosecond, 987 * time.Nanosecond} {
		claimed, _, err := store.claimWorkspaceReclaim(ctx, candidates[0], window, nil, closed.Add(fraction))
		if err != nil {
			t.Fatal(err)
		}
		attempt := candidates[0].WithRecord(*claimed)
		deadline := claimed.ReclaimClaim.ExpiresAt
		if err := store.ReconcileWorkspaceLease(ctx, attempt, deadline.Add(-time.Nanosecond)); err != nil {
			t.Fatal(err)
		}
		if current, err := store.TaskWorkspace(ctx, "backend", operation); err != nil || current == nil || current.ReclaimClaim == nil {
			t.Fatalf("released a live claim before %v: %+v, %v", deadline, current, err)
		}
		if err := store.ReconcileWorkspaceLease(ctx, attempt, deadline); err != nil {
			t.Fatal(err)
		}
		current, err := store.TaskWorkspace(ctx, "backend", operation)
		if err != nil || current == nil || current.ReclaimClaim != nil || current.State != "failed" || current.Revision != claimed.Revision+1 {
			t.Fatalf("claim still held at %v: %+v, %v", deadline, current, err)
		}
		candidates[0] = attempt.WithRecord(*current)
	}
}

func TestWorkspaceReclaimRechecksTreeAndRetention(t *testing.T) {
	st := backendDB(t)
	ctx := t.Context()
	const op = "op_tree_guard"
	plan := backendPlan(t, st, op, nil)
	record, err := st.BeginTaskWorkspace(ctx, "backend", op, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	record.State = "failed"
	record.NodeOperationID = op
	record, err = st.SaveTaskWorkspaceResult(ctx, "backend", op, record.Revision, *record)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	window := taskworkspace.ReclaimWindow{Setting: taskworkspace.RetentionSetting{Since: now.Add(-time.Hour), Override: "immediate"}, Cutoff: now}
	if err := st.PutSetting(ctx, taskworkspace.RetentionSettingKey, window.Setting); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateTodo(ctx, "backend", nil, nil, new(true), now); err != nil {
		t.Fatal(err)
	}
	original := taskworkspace.NewReclaimCandidate(*record, now, 0)
	if _, err := st.UpdateTodo(ctx, "backend", nil, nil, new(false), now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateTodo(ctx, "backend", nil, nil, new(true), now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ClaimWorkspaceReclaim(ctx, original, window); err == nil {
		t.Fatal("a reopen with the same completion time did not invalidate the old claim")
	}
	rows, err := st.ReclaimCandidates(ctx, "assistant", window)
	if err != nil || len(rows) != 1 {
		t.Fatalf("new completion: %+v %v", rows, err)
	}
	claimed, proofs, err := st.ClaimWorkspaceReclaim(ctx, rows[0], window)
	if err != nil {
		t.Fatal(err)
	}
	candidate := rows[0].WithRecord(*claimed)
	if err := st.CheckWorkspaceClaim(ctx, candidate, proofs, window); err != nil {
		t.Fatal(err)
	}
	if err := st.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO session_tree_nodes
			(machine_id,session_id,root_machine,root_session,depth,max_depth,max_active_children,max_tree_active,workspace_path)
			VALUES ($1,'tree',$1,'tree',0,1,1,1,$2)`, plan.Source.MachineID, plan.RootPath+"/nested")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CheckWorkspaceClaim(ctx, candidate, proofs, window); err == nil {
		t.Fatal("a new tree occupant did not invalidate the claim")
	}
	if err := st.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE session_tree_nodes SET machine_id='absorbed',root_machine='absorbed' WHERE session_id='tree'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CheckWorkspaceClaim(ctx, candidate.WithAliases([]string{"absorbed"}), proofs, window); err == nil {
		t.Fatal("an active tree under a physical alias did not invalidate the claim")
	}
	if err := st.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE session_tree_nodes SET state='completed' WHERE session_id='tree'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CheckWorkspaceClaim(ctx, candidate, proofs, window); err != nil {
		t.Fatal(err)
	}
	disabled := window.Setting
	disabled.Override = taskworkspace.RetentionOff
	if err := st.PutSetting(ctx, taskworkspace.RetentionSettingKey, disabled); err != nil {
		t.Fatal(err)
	}
	if err := st.CheckWorkspaceClaim(ctx, candidate, proofs, window); err == nil {
		t.Fatal("retention changed while the claim was outstanding")
	}
}

func TestWorkspaceMergeProofRequiresCurrentDeliveryBinding(t *testing.T) {
	st := backendDB(t)
	ctx := t.Context()
	const todo, op = "backend", "op_delivery"
	set, err := st.TodoRepositories(ctx, todo)
	if err != nil {
		t.Fatal(err)
	}
	identity := set.Repositories[0].SourceSnapshot.Identity
	links := repositorywire.LinksInput{ExpectedRevision: &set.Revision}
	for number, role := range map[string]string{"1": "delivery", "2": "reference", "3": "delivery"} {
		links.Links = append(links.Links, repositorywire.LinkInput{URL: identity.CanonicalURL + "/pull/" + number, Role: role})
	}
	if _, err := st.SetTodoRepositoryLinks(ctx, todo, "web", links); err != nil {
		t.Fatal(err)
	}
	backendPlan(t, st, op, nil)
	r, err := st.BeginTaskWorkspace(ctx, todo, op, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	// The delivery evidence survives even if preparation was interrupted.
	r.State = "failed"
	r.NodeOperationID = op
	if r, err = st.SaveTaskWorkspaceResult(ctx, todo, op, r.Revision, *r); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	proof := taskworkspace.MergeProof{Repository: identity, PRURL: identity.CanonicalURL + "/pull/1",
		HeadOID: repositorywire.CommitOID(strings.Repeat("1", 40)), ResultOID: repositorywire.CommitOID(strings.Repeat("2", 40)), MergedAt: now.Add(-time.Minute)}
	reference, short, wrong := proof, proof, proof
	reference.PRURL = identity.CanonicalURL + "/pull/2"
	short.HeadOID = short.HeadOID[:7]
	wrong.Repository.Path = "example/other"
	for _, p := range []taskworkspace.MergeProof{reference, short, wrong} {
		if changed, err := st.SaveWorkspaceDeliveryMerge(ctx, "assistant", todo, p); changed || err != nil {
			t.Fatalf("accepted inadequate proof %+v: %v %v", p, changed, err)
		}
	}
	if changed, err := st.SaveWorkspaceDeliveryMerge(ctx, "assistant", todo, proof); !changed || err != nil {
		t.Fatalf("record delivery: %v %v", changed, err)
	}
	setting := taskworkspace.RetentionSetting{Since: now.Add(-time.Hour), Override: "immediate"}
	if err := st.PutSetting(ctx, taskworkspace.RetentionSettingKey, setting); err != nil {
		t.Fatal(err)
	}
	window := taskworkspace.ReclaimWindow{Setting: setting, Cutoff: now}
	if rows, err := st.ReclaimCandidates(ctx, "assistant", window); len(rows) != 0 || err != nil {
		t.Fatalf("a delivery merge made an open task eligible: %+v %v", rows, err)
	}
	if _, err := st.UpdateTodo(ctx, todo, nil, nil, new(true), now); err != nil {
		t.Fatal(err)
	}
	candidate := func() taskworkspace.ReclaimCandidate {
		t.Helper()
		rows, err := st.ReclaimCandidates(ctx, "assistant", window)
		if err != nil || len(rows) != 1 {
			t.Fatalf("closed candidates: %+v %v", rows, err)
		}
		return rows[0]
	}
	wantProbe := []string{identity.CanonicalURL + "/pull/3"}
	if urls, err := st.TakeWorkspaceMergeProbes(ctx, candidate()); err != nil || !slices.Equal(urls, wantProbe) {
		t.Fatalf("targeted lookups: %v %v", urls, err)
	}
	if urls, err := st.TakeWorkspaceMergeProbes(ctx, candidate()); err != nil || len(urls) != 0 {
		t.Fatalf("repeated targeted lookups: %v %v", urls, err)
	}
	claim := func(want ...taskworkspace.MergeProof) {
		t.Helper()
		claimed, got, err := st.ClaimWorkspaceReclaim(ctx, candidate(), window)
		if err != nil || !slices.EqualFunc(want, got, func(a, b taskworkspace.MergeProof) bool {
			return a.HeadOID == b.HeadOID && a.ResultOID == b.ResultOID && a.Repository == b.Repository &&
				a.PRURL == b.PRURL && a.MergedAt.Equal(b.MergedAt)
		}) {
			t.Fatalf("claim evidence: %+v %v, want %+v", got, err, want)
		}
		check := st.CheckWorkspaceClaim(ctx, candidate(), got, window)
		if (check != nil) != (len(claimed.DeliveryMerges) > 1) {
			t.Fatalf("conflicting delivery evidence must block removal: %+v, %v", claimed.DeliveryMerges, check)
		}
		reply := *claimed
		reply.NodeOperationID, reply.ReclaimAttempt = op, claimed.ReclaimClaim.Attempt
		reply.Error = taskworkspace.Failure("worktree_dirty", "reclaim", op, "web", "")
		if err := st.SaveWorkspaceReclaim(ctx, candidate(), reply); err != nil {
			t.Fatal(err)
		}
	}
	claim(proof)
	if _, err := st.SetTodoRepositoryLinkRole(ctx, todo, proof.PRURL, "reference"); err != nil {
		t.Fatal(err)
	}
	claim()
	if _, err := st.SetTodoRepositoryLinkRole(ctx, todo, proof.PRURL, "delivery"); err != nil {
		t.Fatal(err)
	}
	conflict := proof
	conflict.HeadOID = repositorywire.CommitOID(strings.Repeat("3", 40))
	if changed, err := st.SaveWorkspaceDeliveryMerge(ctx, "assistant", todo, conflict); err != nil || !changed {
		t.Fatalf("record conflict: %v %v", changed, err)
	}
	claim()
	if saved, _ := candidate().Snapshot(); len(saved.DeliveryMerges) != 2 || saved.DeliveryMerges[0].HeadOID != proof.HeadOID || saved.ReclaimError == nil || saved.ReclaimError.Code != "worktree_dirty" {
		t.Fatalf("merge history or refusal lost: %+v", saved)
	}
}
