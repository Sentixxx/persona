package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/proto"
)

var (
	// ErrProjectInvalid reports malformed project fields (id, directories, duplicate primary).
	ErrProjectInvalid = errors.New("invalid project")
	// ErrProjectNotFound reports a missing project record.
	ErrProjectNotFound = errors.New("project not found")
	// ErrProjectRevision reports an optimistic concurrency conflict on PUT /api/v1/projects/{id}.
	ErrProjectRevision = errors.New("project revision conflict")
)

var coreProjectIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// NormalizeCoreProject validates and normalizes a CoreProject save payload.
// Each machine may declare at most one primary directory and any number of secondary directories.
func NormalizeCoreProject(id string, req proto.CoreProjectSaveRequest) (proto.CoreProject, error) {
	id = strings.TrimSpace(strings.ToLower(id))
	if !coreProjectIDRe.MatchString(id) {
		return proto.CoreProject{}, fmt.Errorf("%w: id %q must match [a-z0-9][a-z0-9_-]{0,63}", ErrProjectInvalid, id)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = id
	}

	dirs := make([]proto.ProjectDirectory, 0, len(req.Directories))
	primaryByMachine := make(map[string]bool)
	seenPath := make(map[string]bool)
	for _, raw := range req.Directories {
		mid := strings.TrimSpace(raw.MachineID)
		path := strings.TrimSpace(raw.Path)
		if mid == "" || path == "" {
			return proto.CoreProject{}, fmt.Errorf("%w: each directory requires machine_id and path", ErrProjectInvalid)
		}
		role := raw.Role
		if role == "" {
			if !primaryByMachine[mid] {
				role = proto.ProjectDirPrimary
			} else {
				role = proto.ProjectDirSecondary
			}
		}
		if !role.Valid() {
			return proto.CoreProject{}, fmt.Errorf("%w: invalid directory role %q", ErrProjectInvalid, role)
		}
		if role == proto.ProjectDirPrimary {
			if primaryByMachine[mid] {
				return proto.CoreProject{}, fmt.Errorf("%w: machine %q may have at most one primary directory", ErrProjectInvalid, mid)
			}
			primaryByMachine[mid] = true
		}
		dupKey := mid + "\x00" + path
		if seenPath[dupKey] {
			return proto.CoreProject{}, fmt.Errorf("%w: duplicate directory %q on machine %q", ErrProjectInvalid, path, mid)
		}
		seenPath[dupKey] = true
		dirs = append(dirs, proto.ProjectDirectory{
			MachineID: mid,
			Path:      path,
			Role:      role,
			Label:     strings.TrimSpace(raw.Label),
			ReadOnly:  raw.ReadOnly,
		})
	}

	return proto.CoreProject{
		ID:           id,
		Name:         name,
		Description:  strings.TrimSpace(req.Description),
		Repo:         strings.TrimSpace(req.Repo),
		Directories:  dirs,
		DefaultPool:  strings.TrimSpace(req.DefaultPool),
		Zone:         strings.TrimSpace(req.Zone),
		Instructions: strings.TrimSpace(req.Instructions),
	}, nil
}

const coreProjectCols = `id, name, description, repo, directories, default_pool, zone, instructions, revision, created_at, updated_at`

func scanCoreProject(row pgx.Row) (proto.CoreProject, bool, error) {
	var p proto.CoreProject
	var dirsJSON []byte
	err := row.Scan(
		&p.ID, &p.Name, &p.Description, &p.Repo, &dirsJSON,
		&p.DefaultPool, &p.Zone, &p.Instructions, &p.Revision, &p.CreatedAt, &p.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return proto.CoreProject{}, false, nil
	}
	if err != nil {
		return proto.CoreProject{}, false, err
	}
	if len(dirsJSON) > 0 {
		if err := json.Unmarshal(dirsJSON, &p.Directories); err != nil {
			return proto.CoreProject{}, false, fmt.Errorf("decode project directories: %w", err)
		}
	}
	if p.Directories == nil {
		p.Directories = []proto.ProjectDirectory{}
	}
	return p, true, nil
}

// CoreProjectList returns all saved projects ordered by most recently updated.
func (d *DB) CoreProjectList(ctx context.Context) ([]proto.CoreProject, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+coreProjectCols+` FROM core_projects ORDER BY updated_at DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.CoreProject{}
	for rows.Next() {
		p, ok, err := scanCoreProject(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

// CoreProjectGet returns a single CoreProject by id, or nil when absent.
func (d *DB) CoreProjectGet(ctx context.Context, id string) (*proto.CoreProject, error) {
	p, ok, err := scanCoreProject(d.pool.QueryRow(ctx,
		`SELECT `+coreProjectCols+` FROM core_projects WHERE id=$1`, strings.TrimSpace(strings.ToLower(id))))
	if err != nil || !ok {
		return nil, err
	}
	return &p, nil
}

// CoreProjectUpsert creates or updates a CoreProject with optional optimistic revision check.
func (d *DB) CoreProjectUpsert(ctx context.Context, id string, req proto.CoreProjectSaveRequest) (proto.CoreProject, error) {
	norm, err := NormalizeCoreProject(id, req)
	if err != nil {
		return proto.CoreProject{}, err
	}
	dirsJSON, err := json.Marshal(norm.Directories)
	if err != nil {
		return proto.CoreProject{}, err
	}
	var out proto.CoreProject
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		cur, exists, err := scanCoreProject(tx.QueryRow(ctx,
			`SELECT `+coreProjectCols+` FROM core_projects WHERE id=$1 FOR UPDATE`, norm.ID))
		if err != nil {
			return err
		}
		if exists {
			if req.ExpectedRevision != nil && *req.ExpectedRevision != cur.Revision {
				return fmt.Errorf("%w: expected %d, actual %d", ErrProjectRevision, *req.ExpectedRevision, cur.Revision)
			}
			updated, _, err := scanCoreProject(tx.QueryRow(ctx, `UPDATE core_projects
				SET name=$2, description=$3, repo=$4, directories=$5, default_pool=$6, zone=$7,
				    instructions=$8, revision=revision+1, updated_at=now()
				WHERE id=$1 RETURNING `+coreProjectCols,
				norm.ID, norm.Name, norm.Description, norm.Repo, dirsJSON,
				norm.DefaultPool, norm.Zone, norm.Instructions))
			if err != nil {
				return err
			}
			out = updated
			return nil
		}
		if req.ExpectedRevision != nil && *req.ExpectedRevision != 0 {
			return fmt.Errorf("%w: project %q does not exist", ErrProjectRevision, norm.ID)
		}
		inserted, _, err := scanCoreProject(tx.QueryRow(ctx, `INSERT INTO core_projects (
				id, name, description, repo, directories, default_pool, zone, instructions, revision, created_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,1,now(),now())
			RETURNING `+coreProjectCols,
			norm.ID, norm.Name, norm.Description, norm.Repo, dirsJSON,
			norm.DefaultPool, norm.Zone, norm.Instructions))
		if err != nil {
			return err
		}
		out = inserted
		return nil
	})
	return out, err
}

// CoreProjectDelete removes a project and unlinks any sessions referencing it without deleting the sessions.
func (d *DB) CoreProjectDelete(ctx context.Context, id string) error {
	id = strings.TrimSpace(strings.ToLower(id))
	if id == "" {
		return fmt.Errorf("%w: id is required", ErrProjectInvalid)
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM core_projects WHERE id=$1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: %s", ErrProjectNotFound, id)
		}
		if _, err := tx.Exec(ctx, `UPDATE session_tree_nodes SET project_id='', updated_at=now() WHERE project_id=$1`, id); err != nil {
			return err
		}
		return nil
	})
}
