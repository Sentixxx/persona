package proto

import (
	"slices"
	"strings"
	"time"
)

// ProjectDirectoryRole distinguishes a machine's primary working directory from secondary reference/companion directories.
type ProjectDirectoryRole string

const (
	ProjectDirPrimary   ProjectDirectoryRole = "primary"
	ProjectDirSecondary ProjectDirectoryRole = "secondary"
)

// Valid reports whether r is a recognized directory role.
func (r ProjectDirectoryRole) Valid() bool {
	return r == ProjectDirPrimary || r == ProjectDirSecondary
}

// ProjectDirectory binds one directory on one machine to a CoreProject.
// Each machine in a project may have at most one primary directory and any number of secondary directories.
type ProjectDirectory struct {
	MachineID string               `json:"machine_id"`
	Path      string               `json:"path"`
	Role      ProjectDirectoryRole `json:"role"`
	Label     string               `json:"label,omitempty"`
	ReadOnly  bool                 `json:"read_only,omitempty"`
}

// CoreProject is a lightweight cross-machine workspace directory group with optional default execution pool,
// topology zone, and instructions. Sessions optionally reference it via project_id without being forced to run
// inside one of its directories.
type CoreProject struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	Description  string             `json:"description,omitempty"`
	Repo         string             `json:"repo,omitempty"`
	Directories  []ProjectDirectory `json:"directories"`
	DefaultPool  string             `json:"default_pool,omitempty"`
	Zone         string             `json:"zone,omitempty"`
	Instructions string             `json:"instructions,omitempty"`
	Revision     int64              `json:"revision"`
	CreatedAt    time.Time          `json:"created_at,omitzero"`
	UpdatedAt    time.Time          `json:"updated_at,omitzero"`
}

// MachineDirs returns a map of machine_id -> primary directory path suitable for execution pool resolution.
// If a machine only has secondary directories, the first directory path for that machine is used as fallback.
func (p CoreProject) MachineDirs() map[string]string {
	out := make(map[string]string)
	for _, d := range p.Directories {
		mid := strings.TrimSpace(d.MachineID)
		path := strings.TrimSpace(d.Path)
		if mid == "" || path == "" {
			continue
		}
		if d.Role == ProjectDirPrimary {
			out[mid] = path
		} else if _, exists := out[mid]; !exists {
			out[mid] = path
		}
	}
	return out
}

// Machines returns the deduplicated machine IDs referenced by this project's directories.
func (p CoreProject) Machines() []string {
	var out []string
	for _, d := range p.Directories {
		mid := strings.TrimSpace(d.MachineID)
		if mid != "" && !slices.Contains(out, mid) {
			out = append(out, mid)
		}
	}
	return out
}

// CoreProjectCatalogView is returned by GET /api/v1/projects.
type CoreProjectCatalogView struct {
	Projects []CoreProject `json:"projects"`
}

// CoreProjectSaveRequest is the body of PUT /api/v1/projects/{id}.
type CoreProjectSaveRequest struct {
	Name             string             `json:"name"`
	Description      string             `json:"description,omitempty"`
	Repo             string             `json:"repo,omitempty"`
	Directories      []ProjectDirectory `json:"directories"`
	DefaultPool      string             `json:"default_pool,omitempty"`
	Zone             string             `json:"zone,omitempty"`
	Instructions     string             `json:"instructions,omitempty"`
	ExpectedRevision *int64             `json:"revision,omitempty"`
}
