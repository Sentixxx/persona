package db

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestUnlinkTodoAgentParentSemantics(t *testing.T) {
	for _, missing := range []bool{false, true} {
		name := "completed todo"
		if missing {
			name = "missing todo"
		}
		t.Run(name, func(t *testing.T) {
			d := open(t)
			ctx := context.Background()
			now := time.Now().UTC()
			if !missing {
				if err := d.CreateTodo(ctx, TodoRow{ID: "parent", Title: "Example task", CreatedAt: now, UpdatedAt: now}); err != nil {
					t.Fatal(err)
				}
				if _, err := d.LinkTodoAgent(ctx, "parent", "machine-1", "session-1", "", "", "", "", now); err != nil {
					t.Fatal(err)
				}
				done := true
				if _, err := d.UpdateTodo(ctx, "parent", nil, nil, &done, now); err != nil {
					t.Fatal(err)
				}
			}
			err := d.UnlinkTodoAgent(ctx, "parent", "machine-1", "session-1")
			if missing {
				if err != ErrTodoNotFound {
					t.Fatalf("missing parent: %v", err)
				}
			} else if err != nil {
				t.Fatalf("completed parent cannot unlink: %v", err)
			}
			links, err := d.ListAllTodoAgents(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if missing {
				if len(links) != 0 {
					t.Fatalf("missing parent created a link: %+v", links)
				}
			} else if len(links) != 1 || links[0].ReleasedAt == nil || links[0].DismissedAt == nil {
				t.Fatalf("completed parent did not soft unlink: %+v", links)
			}
		})
	}
}

func TestTodoAgentMembershipSerializesBeforeParentLocks(t *testing.T) {
	d := open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()
	for _, id := range []string{"left", "right"} {
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: "Example task", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, todo := range []string{"left", "right"} {
		var id string
		if err := tx.QueryRow(ctx, `SELECT id FROM todos WHERE id = $1 FOR UPDATE`, todo).Scan(&id); err != nil {
			t.Fatal(err)
		}
	}
	var parentPID int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&parentPID); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 2)
	go func() {
		_, err := d.LinkTodoAgent(ctx, "left", "machine-1", "session-1", "", "", "", "", now)
		result <- err
	}()
	go func() {
		_, _, err := d.AutoLinkTodoAgent(ctx, "right", "machine-1", "session-1", "", "", "", "", "chat", "example-chat", now)
		result <- err
	}()
	finished := 0
	defer func() {
		_ = tx.Rollback(context.Background())
		for finished < 2 {
			select {
			case <-result:
				finished++
			case <-ctx.Done():
				return
			}
		}
	}()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND cardinality(pg_blocking_pids(pid)) > 0`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 2 {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("membership transactions did not reach their lock waits")
		}
	}
	var parents int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND $1::int = ANY(pg_blocking_pids(pid))`, parentPID).Scan(&parents); err != nil {
		t.Fatal(err)
	}
	if parents != 1 {
		t.Fatalf("%d membership transactions locked parents before serializing the same agent", parents)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for finished < 2 {
		select {
		case err := <-result:
			finished++
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("membership transactions did not finish")
		}
	}
	links, err := d.ListAllTodoAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	active := 0
	for _, link := range links {
		if link.ReleasedAt == nil && link.DismissedAt == nil {
			active++
		}
	}
	if active != 1 {
		t.Fatalf("%d active links after competing manual and automatic membership", active)
	}
}

func TestUnlinkTodoAgentLocksTodoBeforeAgent(t *testing.T) {
	d := open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()
	if err := d.CreateTodo(ctx, TodoRow{ID: "lock-order", Title: "Example task", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LinkTodoAgent(ctx, "lock-order", "machine-1", "session-1", "", "", "", "", now); err != nil {
		t.Fatal(err)
	}

	// An automatic link locks the parent before touching its agent row.
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var id string
	if err := tx.QueryRow(ctx, `SELECT id FROM todos WHERE id = $1 FOR UPDATE`, "lock-order").Scan(&id); err != nil {
		t.Fatal(err)
	}
	var parentPID int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&parentPID); err != nil {
		t.Fatal(err)
	}
	removed := make(chan error, 1)
	go func() { removed <- d.UnlinkTodoAgent(ctx, "lock-order", "machine-1", "session-1") }()
	finished := false
	defer func() {
		_ = tx.Rollback(context.Background())
		if !finished {
			select {
			case <-removed:
			case <-ctx.Done():
			}
		}
	}()

	// Wait for the other transaction's real lock wait, not a guessed delay.
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		if err := d.pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE datname = current_database()
			AND $1::int = ANY(pg_blocking_pids(pid)))`, parentPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("unlink did not wait for the parent row")
		}
	}

	// A blocked unlink must not hold the row the parent owner needs next.
	var row int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM todo_agents
		WHERE todo_id = $1 AND machine_id = $2 AND session_id = $3 FOR UPDATE NOWAIT`,
		"lock-order", "machine-1", "session-1").Scan(&row); err != nil {
		t.Fatalf("unlink locked the agent before acquiring its parent: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-removed:
		finished = true
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("unlink did not finish after the parent was released")
	}
	links, err := d.ListAllTodoAgents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].ReleasedAt == nil || links[0].DismissedAt == nil {
		t.Fatalf("soft unlink changed: %+v", links)
	}
}

func TestRenameTodoSpaceAndLinkRejectionLockParentsBeforeAgents(t *testing.T) {
	for _, first := range []string{"rename", "rejection"} {
		t.Run(first+"_first", func(t *testing.T) {
			d := open(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			createLinkTestTodos(t, d, "task")
			at := time.Now().UTC()
			if _, err := d.LinkTodoSpace(ctx, "task", "m", "old", at, KeptLinks{}); err != nil {
				t.Fatal(err)
			}
			if _, err := d.LinkTodoAgentWithSource(ctx, "task", "m", "s", "Work", "/work", "codex", "", "space", "m/old", at); err != nil {
				t.Fatal(err)
			}
			link, err := d.TaskLinks().Lookup(ctx, "task", sessionTreeTodoLinkKind, "m/s")
			if err != nil {
				t.Fatal(err)
			}
			tx, err := d.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			var id string
			if err := tx.QueryRow(ctx, `SELECT id FROM todos WHERE id='task' FOR UPDATE`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			var parentPID int
			if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&parentPID); err != nil {
				t.Fatal(err)
			}
			actions := []func() error{
				func() error {
					_, err := d.RenameTodoSpace(ctx, "m", "old", "new", KeptLinks{})
					return err
				},
				func() error {
					_, err := d.TaskLinks().RejectLink(ctx, "task", link.ID, at.Add(time.Second))
					return err
				},
			}
			if first == "rejection" {
				actions[0], actions[1] = actions[1], actions[0]
			}
			results := make(chan error, len(actions))
			started, finished := 0, 0
			defer func() {
				cancel()
				_ = tx.Rollback(context.Background())
				for finished < started {
					select {
					case <-results:
						finished++
					case <-ctx.Done():
						return
					}
				}
			}()
			// Establish each real lock wait before starting the next worker.
			// PostgreSQL can make the second worker wait on the first worker's
			// tuple lock, rather than directly on the parent owner's xid.
			for i, action := range actions {
				started++
				go func() { results <- action() }()
				waitTodoParentLockQueue(t, ctx, d, parentPID, i+1)
			}
			// While both operations wait for the parent, neither may own the
			// agent, link, or workspace row the parent owner needs next.
			for _, query := range []string{
				`SELECT 1 FROM todo_agents WHERE todo_id='task' AND machine_id='m' AND session_id='s' FOR UPDATE NOWAIT`,
				`SELECT 1 FROM task_links WHERE task_id='task' AND kind='session_tree_node' AND external_ref='m/s' FOR UPDATE NOWAIT`,
				`SELECT 1 FROM todo_spaces WHERE todo_id='task' AND machine_id='m' AND space='old' FOR UPDATE NOWAIT`,
			} {
				var row int
				if err := tx.QueryRow(ctx, query).Scan(&row); err != nil {
					t.Fatalf("operation locked a child row before its parent (%s): %v", query, err)
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			for finished < started {
				select {
				case err := <-results:
					finished++
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("rename/rejection did not complete")
				}
			}
			after, err := d.TaskLinks().GetLinkIncludingRejected(ctx, link.ID)
			if err != nil || after.State != "rejected" {
				t.Fatalf("rename/rejection lost tombstone: %+v %v", after, err)
			}
			assertTodoNodeBindings(t, d)
		})
	}
}

func waitTodoParentLockQueue(t *testing.T, ctx context.Context, d *DB, parentPID, want int) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	// Follow the entire blocking graph: one waiter can hold a granted tuple
	// lock while waiting on the parent's transactionid, and the next waiter
	// queues behind that tuple lock. Counting only direct blockers misses it.
	const query = `WITH RECURSIVE blocked(pid) AS (
      SELECT $1::int
      UNION
      SELECT a.pid FROM blocked b JOIN pg_stat_activity a
        ON b.pid=ANY(pg_blocking_pids(a.pid))
      WHERE a.datname=current_database()
    )
    SELECT count(*),
      count(*) FILTER (WHERE EXISTS (SELECT 1 FROM pg_locks l
        WHERE l.pid=a.pid AND l.granted AND l.locktype='relation'
          AND l.relation='todos'::regclass AND l.mode='RowShareLock')
        AND EXISTS (SELECT 1 FROM pg_locks l WHERE l.pid=a.pid AND NOT l.granted
          AND (l.locktype='transactionid' OR (l.locktype='tuple' AND l.relation='todos'::regclass)))),
      count(*) FILTER (WHERE $1::int=ANY(pg_blocking_pids(a.pid))),
      COALESCE(jsonb_agg(jsonb_build_object('pid',a.pid,'blocked_by',pg_blocking_pids(a.pid),'query',a.query,
        'locks',(SELECT jsonb_agg(jsonb_build_object('type',l.locktype,'mode',l.mode,'granted',l.granted,
          'relation',l.relation::regclass::text,'transactionid',l.transactionid::text,'page',l.page,'tuple',l.tuple)
          ORDER BY l.locktype,l.relation,l.mode,l.granted)
          FROM pg_locks l WHERE l.pid=a.pid AND (l.locktype IN ('tuple','transactionid')
            OR l.relation IN ('todos'::regclass,'todo_agents'::regclass,'task_links'::regclass,'todo_spaces'::regclass))))
        ORDER BY a.pid),'[]'::jsonb)::text
    FROM blocked b JOIN pg_stat_activity a USING (pid) WHERE b.pid<>$1`
	var waiting, parents, direct int
	var evidence string
	for {
		if err := d.pool.QueryRow(ctx, query, parentPID).Scan(&waiting, &parents, &direct, &evidence); err != nil {
			t.Fatalf("observe parent %d lock queue: %v; last waiters=%d parent waiters=%d direct=%d locks=%s", parentPID, err, waiting, parents, direct, evidence)
		}
		if waiting == want && parents == want {
			t.Logf("parent %d: waiters=%d direct=%d; pg_locks=%s", parentPID, waiting, direct, evidence)
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("operations did not join parent %d lock queue: want=%d waiters=%d parent waiters=%d direct=%d locks=%s", parentPID, want, waiting, parents, direct, evidence)
		}
	}
}

func TestTodoAgentMoveDoesNotLockReleasedHistory(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		name := "manual"
		if automatic {
			name = "automatic"
		}
		t.Run(name, func(t *testing.T) {
			d := open(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			createLinkTestTodos(t, d, "A", "B", "C")
			at := time.Now().UTC()
			for _, binding := range []struct{ task, session string }{{"A", "s1"}, {"B", "s1"}, {"A", "s2"}} {
				if _, err := d.LinkTodoAgent(ctx, binding.task, "m", binding.session, "Work", "/work", "codex", "", at); err != nil {
					t.Fatal(err)
				}
			}
			history, err := d.TaskLinks().Lookup(ctx, "A", sessionTreeTodoLinkKind, "m/s1")
			if err != nil {
				t.Fatal(err)
			}
			lockParent := func(id string) (pgx.Tx, int) {
				t.Helper()
				tx, err := d.pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				var held string
				if err := tx.QueryRow(ctx, `SELECT id FROM todos WHERE id=$1 FOR UPDATE`, id).Scan(&held); err != nil {
					t.Fatal(err)
				}
				var pid int
				if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
					t.Fatal(err)
				}
				return tx, pid
			}
			parentA, pidA := lockParent("A")
			parentC, pidC := lockParent("C")
			moved := make(chan error, 1)
			other := make(chan error, 1)
			firstFinished, secondStarted, secondFinished := false, false, false
			defer func() {
				cancel()
				_ = parentA.Rollback(context.Background())
				_ = parentC.Rollback(context.Background())
				if !firstFinished {
					select {
					case <-moved:
					case <-ctx.Done():
					}
				}
				if secondStarted && !secondFinished {
					select {
					case <-other:
					case <-ctx.Done():
					}
				}
			}()
			go func() {
				if automatic {
					_, _, err := d.AutoLinkTodoAgent(ctx, "C", "m", "s1", "Move", "/work", "codex", "", "manual", "", at.Add(time.Second))
					moved <- err
				} else {
					_, err := d.LinkTodoAgent(ctx, "C", "m", "s1", "Move", "/work", "codex", "", at.Add(time.Second))
					moved <- err
				}
			}()
			// s1 -> C has acquired B in its ordered parent set and waits on C.
			waitTodoParentLockQueue(t, ctx, d, pidC, 1)
			var movingPID int
			if err := d.pool.QueryRow(ctx, `SELECT pid FROM pg_stat_activity WHERE datname=current_database()
              AND $1::int=ANY(pg_blocking_pids(pid))`, pidC).Scan(&movingPID); err != nil {
				t.Fatal(err)
			}
			secondStarted = true
			go func() {
				_, err := d.LinkTodoAgent(ctx, "B", "m", "s2", "Other move", "/work", "codex", "", at.Add(time.Second))
				other <- err
			}()
			// s2: A -> B is waiting for A before it can acquire B.
			waitTodoParentLockQueue(t, ctx, d, pidA, 1)
			if err := parentC.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			ticker := time.NewTicker(5 * time.Millisecond)
			defer ticker.Stop()
			for !firstFinished {
				select {
				case err := <-moved:
					firstFinished = true
					if err != nil {
						t.Fatal(err)
					}
				default:
					var expanded bool
					if err := d.pool.QueryRow(ctx, `WITH RECURSIVE blocked(pid) AS (
                      SELECT $1::int UNION SELECT a.pid FROM blocked b JOIN pg_stat_activity a
                        ON b.pid=ANY(pg_blocking_pids(a.pid)) WHERE a.datname=current_database())
                      SELECT EXISTS(SELECT 1 FROM blocked WHERE pid=$2)`, pidA, movingPID).Scan(&expanded); err != nil {
						t.Fatal(err)
					}
					if expanded {
						t.Fatal("s1 -> C expanded its B/C lock set to the historical parent A while holding B")
					}
					select {
					case <-ticker.C:
					case <-ctx.Done():
						t.Fatal("s1 -> C did not finish while the historical parent A was locked")
					}
				}
			}
			// No operation on s1 may refresh its already-released A membership.
			after, err := d.TaskLinks().Lookup(ctx, "A", sessionTreeTodoLinkKind, "m/s1")
			if err != nil || string(after.MetaJSON) != string(history.MetaJSON) || !after.UpdatedAt.Equal(history.UpdatedAt) {
				t.Fatalf("move rewrote released history: before=%+v after=%+v err=%v", history, after, err)
			}
			if err := parentA.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-other:
				secondFinished = true
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("s2: A -> B did not finish")
			}
			assertTodoNodeBindings(t, d)
		})
	}
}
