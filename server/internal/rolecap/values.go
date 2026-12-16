package rolecap

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// ProjectID identifies a project. The zero ProjectID is a defect.
type ProjectID struct{ project string }

// ParseProjectID parses an identifier without whitespace.
func ParseProjectID(raw string) (out outcome.Of[ProjectID, Fail]) {
	if raw == "" || strings.ContainsFunc(raw, unicode.IsSpace) {
		return out.Err(invalidInput("rolecap.project.invalid", "project"))
	}
	return out.Ok(ProjectID{project: raw})
}

// Scope limits a policy to one project or covers all projects. The zero Scope is a defect.
type Scope struct{ scope scopeBoundary }

type scopeBoundary interface{ scopeBoundary() }

type globalBoundary struct{}

func (globalBoundary) scopeBoundary() {}

type projectBoundary struct{ project ProjectID }

func (projectBoundary) scopeBoundary() {}

// ScopeGlobal covers all targets.
func ScopeGlobal() Scope { return Scope{scope: globalBoundary{}} }

// ScopeProject covers only project.
func ScopeProject(project ProjectID) Scope {
	if project == (ProjectID{}) {
		defect.Raise("rolecap.ScopeProject", "the zero ProjectID")
	}
	return Scope{scope: projectBoundary{project: project}}
}

// Covers reports whether s grants access to the entire target scope.
func (s Scope) Covers(target Scope) bool {
	const op = "rolecap.Scope.Covers"
	s.known(op)
	target.known(op)
	return s == ScopeGlobal() || s == target
}

func (s Scope) known(op string) {
	if s.scope == nil {
		defect.Raise(op, "the zero Scope")
	}
}

// Tool identifies an MCP tool by name. The zero Tool is a defect.
type Tool struct{ tool string }

// ParseTool parses a nonempty MCP tool name using ASCII letters, digits, dots, underscores and hyphens.
func ParseTool(raw string) (out outcome.Of[Tool, Fail]) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-"
	if raw == "" || strings.Trim(raw, alphabet) != "" {
		return out.Err(invalidInput("rolecap.tool.invalid", "tool"))
	}
	return out.Ok(Tool{tool: raw})
}
