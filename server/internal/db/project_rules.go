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
		rules, err := change(CloneProjectRuleset(old))
		if err != nil {
			return err
		}
		projects, err := listProjects(ctx, tx)
		if err != nil {
			return err
		}
		saved, err = NextProjectRules(old, rules, projects)
		if err != nil || saved.Revision == old.Revision {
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

// CloneProjectRuleset gives a mutation its own copy of the stored rules.
func CloneProjectRuleset(set assistantwire.ProjectRuleset) assistantwire.ProjectRuleset {
	set.Revision = max(1, set.Revision)
	set.Rules = slices.AppendSeq([]assistantwire.ProjectRule{}, slices.Values(set.Rules))
	for i := range set.Rules {
		r := &set.Rules[i]
		r.SubjectKinds = slices.Clone(r.SubjectKinds)
		r.Conditions.Folders = slices.Clone(r.Conditions.Folders)
		r.Conditions.Repos = slices.Clone(r.Conditions.Repos)
		r.Conditions.Keywords = slices.Clone(r.Conditions.Keywords)
		r.Conditions.Channels = slices.Clone(r.Conditions.Channels)
		r.Conditions.ChannelRefs = slices.Clone(r.Conditions.ChannelRefs)
	}
	return set
}

// SameProjectRuleSpec compares the editable fields of two rules.
func SameProjectRuleSpec(a, b assistantwire.ProjectRuleSpec) bool {
	return a.Enabled == b.Enabled && a.ProjectID == b.ProjectID && a.NodeKey == b.NodeKey && a.Note == b.Note && a.RoutingRuleID == b.RoutingRuleID && a.RoutingSource == b.RoutingSource &&
		slices.Equal(a.SubjectKinds, b.SubjectKinds) &&
		slices.Equal(a.Conditions.Folders, b.Conditions.Folders) && slices.Equal(a.Conditions.Repos, b.Conditions.Repos) &&
		slices.Equal(a.Conditions.Keywords, b.Conditions.Keywords) && slices.Equal(a.Conditions.Channels, b.Conditions.Channels) &&
		slices.Equal(a.Conditions.ChannelRefs, b.Conditions.ChannelRefs)
}

// ResolveProjectRuleTarget binds a compatibility ID and a node key to the same project.
func ResolveProjectRuleTarget(projects []assistantwire.ProjectRecord, spec assistantwire.ProjectRuleSpec) (assistantwire.ProjectRuleSpec, error) {
	for _, p := range projects {
		if spec.NodeKey != "" && p.NodeKey == spec.NodeKey && (spec.ProjectID == "" || p.ID == spec.ProjectID) ||
			spec.NodeKey == "" && p.ID == spec.ProjectID {
			spec.NodeKey, spec.ProjectID = p.NodeKey, p.ID
			return spec, nil
		}
	}
	return spec, ErrProjectLinkTarget
}

// NextProjectRules gives both stores the same ordering, target checks and revision.
func NextProjectRules(old assistantwire.ProjectRuleset, rules []assistantwire.ProjectRule,
	projects []assistantwire.ProjectRecord,
) (assistantwire.ProjectRuleset, error) {
	rules = slices.AppendSeq([]assistantwire.ProjectRule{}, slices.Values(rules))
	slices.SortFunc(rules, func(a, b assistantwire.ProjectRule) int { return cmp.Compare(a.Priority, b.Priority) })
	ids := make(map[assistantwire.ProjectRuleID]bool, len(rules))
	for i, rule := range rules {
		if rule.ID == "" || ids[rule.ID] {
			return assistantwire.ProjectRuleset{}, ErrProjectConflict
		}
		ids[rule.ID] = true
		target, err := ResolveProjectRuleTarget(projects, rule.ProjectRuleSpec)
		if err != nil {
			return assistantwire.ProjectRuleset{}, err
		}
		rules[i].ProjectRuleSpec = target
		if i > 0 && rules[i-1].Priority == rule.Priority {
			return assistantwire.ProjectRuleset{}, ErrProjectConflict
		}
	}
	if slices.EqualFunc(old.Rules, rules, func(a, b assistantwire.ProjectRule) bool {
		return a.ID == b.ID && a.Priority == b.Priority && a.CreatedAt.Equal(b.CreatedAt) &&
			a.UpdatedAt.Equal(b.UpdatedAt) && SameProjectRuleSpec(a.ProjectRuleSpec, b.ProjectRuleSpec)
	}) {
		return old, nil
	}
	return assistantwire.ProjectRuleset{Revision: old.Revision + 1, Rules: rules}, nil
}

// ProjectCheckoutRemote reads the last confirmed origin for a checkout.
func (s ProjectStore) ProjectCheckoutRemote(ctx context.Context, machine, checkout string) (*string, error) {
	var remote string
	err := s.pool.QueryRow(ctx, `SELECT remote FROM project_checkout_remotes WHERE machine_id = $1 AND checkout = $2`, machine, checkout).Scan(&remote)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &remote, err
}

// RecordProjectCheckoutRemote saves the confirmed origin, including a confirmed missing origin.
func (s ProjectStore) RecordProjectCheckoutRemote(ctx context.Context, machine, checkout, remote string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO project_checkout_remotes (machine_id, checkout, remote) VALUES ($1, $2, $3)
		ON CONFLICT (machine_id, checkout) DO UPDATE SET remote = EXCLUDED.remote
		WHERE project_checkout_remotes.remote IS DISTINCT FROM EXCLUDED.remote`, machine, checkout, remote)
	return err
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
	return s.projectSubjectIDs(ctx, kind, after, limit, false)
}

// ProjectUnsortedSubjectIDs includes filed items so their descendants can be excluded from Unsorted.
func (s ProjectStore) ProjectUnsortedSubjectIDs(ctx context.Context, kind, after string, limit int) ([]string, error) {
	return s.projectSubjectIDs(ctx, kind, after, limit, true)
}

func (s ProjectStore) projectSubjectIDs(ctx context.Context, kind, after string, limit int, includeLocked bool) ([]string, error) {
	var source string
	switch kind {
	case "session":
		source = `SELECT id FROM project_session_attributes WHERE id > $2`
	case "todo":
		source = `SELECT id COLLATE "C" FROM todos WHERE id COLLATE "C" > $2`
	case "inbox_item":
		source = `SELECT id COLLATE "C" FROM inbox_items WHERE id COLLATE "C" > $2`
	default:
		return nil, ErrProjectSubject
	}
	rows, err := s.pool.Query(ctx, `SELECT ids.id FROM (`+source+`
		UNION SELECT subject_id COLLATE "C" FROM session_tree_attachments
			WHERE ($4 OR NOT locked) AND subject_kind = $1 AND subject_id COLLATE "C" > $2
		) ids WHERE ($4 OR NOT EXISTS (SELECT 1 FROM session_tree_attachments p WHERE p.subject_kind = $1 AND p.subject_id = ids.id AND p.locked))
		ORDER BY ids.id LIMIT $3`, kind, after, limit, includeLocked)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ProjectTreeSubjects pages the raw tree identities so the manager encodes them with ProjectSessionKey.
func (s ProjectStore) ProjectTreeSubjects(ctx context.Context, after [2]string, limit int) ([][2]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT machine_id, session_id FROM session_tree_nodes
		WHERE (machine_id, session_id) > ($1, $2) ORDER BY machine_id, session_id LIMIT $3`, after[0], after[1], limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (key [2]string, err error) {
		err = row.Scan(&key[0], &key[1])
		return
	})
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
					Enabled: true, SubjectKinds: kinds, Conditions: conditions, ProjectID: p.ID, NodeKey: p.NodeKey, Note: "migrated from project signals",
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
   UNION SELECT task_id COLLATE "C" FROM task_links WHERE state <> 'rejected' AND (
   (kind = 'inbox_item' AND external_ref = $1) OR ($2 != '' AND (external_ref = $2 OR url = $2)))
 ) linked ORDER BY id LIMIT 1`, id, url).Scan(&todo)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

// ProjectSessionTodos reads unreleased links for a batch of sessions, in the supplied machine order.
func (d *DB) ProjectSessionTodos(ctx context.Context, keys map[[2]string][]string) (map[[2]string]string, error) {
	var canonical, machines, sessions []string
	for key, candidates := range keys {
		for _, machine := range candidates {
			canonical, machines, sessions = append(canonical, key[0]), append(machines, machine), append(sessions, key[1])
		}
	}
	out := make(map[[2]string]string)
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		agents, err := projectedTodoAgentsForSessionsTx(ctx, tx, machines, sessions)
		if err != nil {
			return err
		}
		data, err := todoAgentRecordset(agents)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT DISTINCT ON (m.canonical, m.session_id) m.canonical, m.session_id, a.todo_id
    FROM unnest($1::text[], $2::text[], $3::text[]) WITH ORDINALITY AS m(canonical, machine, session_id, position)
    JOIN jsonb_to_recordset($4::jsonb) AS a(todo_id text,machine_id text,session_id text,released_at timestamptz,dismissed_at timestamptz)
      ON (a.machine_id,a.session_id)=(m.machine,m.session_id)
    JOIN todos t ON t.id = a.todo_id
    WHERE a.released_at IS NULL AND a.dismissed_at IS NULL AND t.done_at IS NULL
    ORDER BY m.canonical, m.session_id, m.position, a.todo_id`, canonical, machines, sessions, data)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key [2]string
			var todo string
			if err := rows.Scan(&key[0], &key[1], &todo); err != nil {
				return err
			}
			out[key] = todo
		}
		return rows.Err()
	})
	return out, err
}
