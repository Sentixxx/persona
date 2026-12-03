package db

import (
	"cmp"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const selectProjectRules = `SELECT revision, rules FROM project_ruleset WHERE singleton`

func scanProjectRules(row interface{ Scan(...any) error }) (set assistantwire.ProjectRuleset, err error) {
	var encoded []byte
	if err = row.Scan(&set.Revision, &encoded); errors.Is(err, pgx.ErrNoRows) {
		return assistantwire.ProjectRuleset{Revision: 1, Rules: []assistantwire.ProjectRule{}}, nil
	} else if err == nil {
		err = json.Unmarshal(encoded, &set.Rules)
	}
	return
}

func lockProjectRules(ctx context.Context, tx pgx.Tx) (assistantwire.ProjectRuleset, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO project_ruleset (revision, rules) VALUES (1, '[]') ON CONFLICT DO NOTHING`); err != nil {
		return assistantwire.ProjectRuleset{}, err
	}
	return scanProjectRules(tx.QueryRow(ctx, selectProjectRules+` FOR UPDATE`))
}

func (s ProjectStore) ProjectRules(ctx context.Context) (assistantwire.ProjectRuleset, error) {
	return scanProjectRules(s.pool.QueryRow(ctx, selectProjectRules))
}

// ChangeProjectRules applies a mutation with the ruleset serialized by the database row lock.
func (s ProjectStore) ChangeProjectRules(ctx context.Context,
	change func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error),
) (saved assistantwire.ProjectRuleset, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := lockProjectRules(ctx, tx)
		if err != nil {
			return err
		}
		rules, err := change(old)
		if err != nil {
			return err
		}
		projects, err := listProjects(ctx, tx)
		if err != nil {
			return err
		}
		saved, err = NextProjectRules(old.Revision, rules, func(id assistantwire.ProjectID) bool {
			return slices.ContainsFunc(projects, func(p assistantwire.ProjectRecord) bool { return p.ID == id })
		})
		if err != nil {
			return err
		}
		return writeProjectRules(ctx, tx, saved)
	})
	return saved, err
}

func writeProjectRules(ctx context.Context, tx pgx.Tx, saved assistantwire.ProjectRuleset) error {
	encoded, err := json.Marshal(saved.Rules)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE project_ruleset SET revision = $1, rules = $2 WHERE singleton`, saved.Revision, encoded)
	return err
}

// NextProjectRules gives both stores the same ordering, target checks and revision.
func NextProjectRules(revision int64, rules []assistantwire.ProjectRule,
	exists func(assistantwire.ProjectID) bool,
) (assistantwire.ProjectRuleset, error) {
	rules = slices.AppendSeq([]assistantwire.ProjectRule{}, slices.Values(rules))
	slices.SortFunc(rules, func(a, b assistantwire.ProjectRule) int { return cmp.Compare(a.Priority, b.Priority) })
	ids := make(map[assistantwire.ProjectRuleID]bool, len(rules))
	for i, rule := range rules {
		if rule.ID == "" || ids[rule.ID] {
			return assistantwire.ProjectRuleset{}, ErrProjectConflict
		}
		ids[rule.ID] = true
		if !exists(rule.ProjectID) {
			return assistantwire.ProjectRuleset{}, ErrProjectLinkTarget
		}
		if i > 0 && rules[i-1].Priority == rule.Priority {
			return assistantwire.ProjectRuleset{}, ErrProjectConflict
		}
	}
	return assistantwire.ProjectRuleset{Revision: revision + 1, Rules: rules}, nil
}

func (s ProjectStore) RecordProjectSessions(ctx context.Context, attrs map[string]assistantwire.ProjectRuleAttributes) error {
	if len(attrs) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, id := range slices.Sorted(maps.Keys(attrs)) {
			attr := attrs[id]
			_, err := tx.Exec(ctx, `INSERT INTO project_session_attributes (id, attributes) VALUES ($1, $2)
				ON CONFLICT (id) DO UPDATE SET attributes = EXCLUDED.attributes
				WHERE project_session_attributes.attributes IS DISTINCT FROM EXCLUDED.attributes`, id, attr)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (s ProjectStore) ProjectSessionAttributes(ctx context.Context, ids []string) (attrs assistantwire.ProjectRuleAttributes, err error) {
	// StorageIDs is canonical first, with historical keys following in stable order.
	err = s.pool.QueryRow(ctx, `SELECT p.attributes FROM unnest($1::text[]) WITH ORDINALITY AS k(id, ordinal)
		JOIN project_session_attributes p ON p.id = k.id ORDER BY k.ordinal LIMIT 1`, ids).Scan(&attrs)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

// ProjectSubjectIDs reads one keyset page of persisted subjects and any existing unlocked filing.
func (s ProjectStore) ProjectSubjectIDs(ctx context.Context, kind, after string, limit int) ([]string, error) {
	var source string
	switch kind {
	case "session":
		source = `SELECT id FROM project_session_attributes WHERE id > $2
			UNION SELECT ('[' || to_json(machine_id)::text || ',' || to_json(session_id)::text || ']') COLLATE "C"
			FROM session_tree_nodes WHERE ('[' || to_json(machine_id)::text || ',' || to_json(session_id)::text || ']') COLLATE "C" > $2`
	case "todo":
		source = `SELECT id COLLATE "C" FROM todos WHERE id COLLATE "C" > $2`
	case "inbox_item":
		source = `SELECT id COLLATE "C" FROM inbox_items WHERE id COLLATE "C" > $2`
	default:
		return nil, ErrProjectSubject
	}
	rows, err := s.pool.Query(ctx, `SELECT ids.id FROM (`+source+`
		UNION SELECT subject_id COLLATE "C" FROM project_assignments
			WHERE NOT locked AND subject_kind = $1 AND subject_id COLLATE "C" > $2
		) ids WHERE NOT EXISTS (SELECT 1 FROM project_assignments p WHERE p.subject_kind = $1 AND p.subject_id = ids.id AND p.locked)
		ORDER BY ids.id LIMIT $3`, kind, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// AppendImportedProjectRules mirrors the SQL migration for a manager importing routing projects for the first time.
func AppendImportedProjectRules(set assistantwire.ProjectRuleset, projects []assistantwire.ProjectRecord) assistantwire.ProjectRuleset {
	projects = slices.Clone(projects)
	slices.SortFunc(projects, func(a, b assistantwire.ProjectRecord) int {
		return cmp.Or(cmp.Compare(b.Signals.Priority, a.Signals.Priority), cmp.Compare(a.ID, b.ID))
	})
	priority := int64(0)
	if len(set.Rules) != 0 {
		priority = set.Rules[len(set.Rules)-1].Priority
	}
	before := len(set.Rules)
	for _, p := range projects {
		appendRule := func(name string, kinds []string, conditions assistantwire.ProjectRuleConditions) {
			priority++
			id := md5.Sum([]byte(string(p.ID) + ":" + name))
			set.Rules = append(set.Rules, assistantwire.ProjectRule{
				ID: assistantwire.ProjectRuleID("legacy-" + hex.EncodeToString(id[:])), Priority: priority, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
				ProjectRuleSpec: assistantwire.ProjectRuleSpec{
					Enabled: true, SubjectKinds: kinds, Conditions: conditions, ProjectID: p.ID, Note: "migrated from project signals",
				},
			})
		}
		if len(p.Signals.Folders) != 0 {
			appendRule("folders", []string{"session"}, assistantwire.ProjectRuleConditions{Folders: p.Signals.Folders})
		}
		// Routing projects only have folder signals. Previously stored Projects are migrated in SQL.
	}
	if len(set.Rules) != before {
		set.Revision++
	}
	return set
}

// IsDerivedProjectSource identifies filings from before inheritance was resolved on reads.
func IsDerivedProjectSource(source string) bool {
	return source == "parent_inherit" || source == "todo_link"
}

// ProjectInboxTodo retrieves a persisted to-do link for an Inbox item.
func (d *DB) ProjectInboxTodo(ctx context.Context, id, url string) (todo string, err error) {
	err = d.pool.QueryRow(ctx, `SELECT id FROM (
   SELECT id COLLATE "C" FROM todos WHERE inbox_item = $1
   UNION SELECT task_id COLLATE "C" FROM task_links WHERE (kind = 'inbox_item' AND external_ref = $1)
   OR ($2 != '' AND (external_ref = $2 OR url = $2))
 ) linked ORDER BY id LIMIT 1`, id, url).Scan(&todo)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

// ProjectSessionTodo reads one unreleased session link, preferring the canonical computer.
func (d *DB) ProjectSessionTodo(ctx context.Context, machines []string, session string) (todo string, err error) {
	err = d.pool.QueryRow(ctx, `SELECT a.todo_id
    FROM unnest($1::text[]) WITH ORDINALITY AS m(machine, position)
    JOIN todo_agents a ON a.machine_id = m.machine
    JOIN todos t ON t.id = a.todo_id
    WHERE a.session_id = $2 AND a.released_at IS NULL AND a.dismissed_at IS NULL AND t.done_at IS NULL
    ORDER BY m.position LIMIT 1`, machines, session).Scan(&todo)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}
