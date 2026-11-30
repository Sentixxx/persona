package kbwire

import (
	"errors"
	"strings"
	"time"
)

// DocID is a controlled knowledge-base document's identifier (kb.put_doc): an ASCII slug of letters, digits, '.',
// '_' and '-', starting and ending with an alphanumeric character, without "..", at most 120 bytes.
type DocID string

// Controlled document write errors.
var (
	// ErrNotDocWriter: the document exists and is a connector's or another writer's.
	ErrNotDocWriter = errors.New("this document is not the caller's own")
	// ErrDocConflict: expected_revision does not match the stored document's revision.
	ErrDocConflict = errors.New("document revision conflict")
	// ErrBadDoc: the write payload violates identifier, size or field constraints.
	ErrBadDoc = errors.New("invalid document")
)

// Bounds of one DocWrite (the RPC's params are at most 1 MiB in all).
const (
	DocWriteMaxIDBytes      = 120
	DocWriteMaxTitleRunes   = 200
	DocWriteMaxSummaryRunes = 1000
	DocWriteMaxBodyBytes    = 512 << 10
	DocWriteMaxCategoryLen  = 40
	DocWriteMaxTags         = 32
	DocWriteMaxTagRunes     = 64
	DocWriteMaxProjects     = 20
)

// SensitiveCategoryNames are Persona's sensitive information categories (docs/assistant/health.md "Information
// categories"). A controlled document in any of these categories is always marked sensitive.
var SensitiveCategoryNames = []string{"health", "finance", "relationships", "emotion", "legal_id"}

// IsSensitiveCategory reports whether cat (case-insensitive) is one of Persona's sensitive information categories.
func IsSensitiveCategory(cat string) bool {
	c := strings.TrimSpace(strings.ToLower(cat))
	for _, s := range SensitiveCategoryNames {
		if c == s {
			return true
		}
	}
	return false
}

// ValidDocID reports whether id is a canonical, traversal-safe document identifier.
func ValidDocID(id string) bool {
	if len(id) == 0 || len(id) > DocWriteMaxIDBytes || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		sep := c == '.' || c == '_' || c == '-'
		if !alnum && !sep {
			return false
		}
		if (i == 0 || i == len(id)-1) && !alnum {
			return false
		}
	}
	return true
}

// NormalizeCategory validates and normalizes an optional document category (lowercase ASCII slug).
// Empty input returns ("", true).
func NormalizeCategory(cat string) (string, bool) {
	c := strings.TrimSpace(strings.ToLower(cat))
	if c == "" {
		return "", true
	}
	if len(c) > DocWriteMaxCategoryLen {
		return "", false
	}
	for i := 0; i < len(c); i++ {
		b := c[i]
		alnum := b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
		sep := b == '_' || b == '-'
		if !alnum && !sep {
			return "", false
		}
		if (i == 0 || i == len(c)-1) && !alnum {
			return "", false
		}
	}
	return c, true
}

// DocWriter records who owns a controlled document and the digest of its last normalized write so retries are
// idempotent without bumping revision or rewriting disk.
type DocWriter struct {
	By  string    `json:"by"`
	Sum string    `json:"sum"`
	At  time.Time `json:"at"`
}

// DocWrite is kb.put_doc's params (and PUT /api/v1/kb/docs/{id}/content's request body).
type DocWrite struct {
	ID               DocID     `json:"id"`
	Title            string    `json:"title"`
	Summary          string    `json:"summary,omitempty"`
	Body             string    `json:"body"`
	Category         string    `json:"category,omitempty"`
	Tags             []string  `json:"tags,omitempty"`
	Sensitive        bool      `json:"sensitive,omitempty"`
	At               time.Time `json:"at,omitzero"`
	Projects         []string  `json:"projects,omitempty"`
	ExpectedRevision *int64    `json:"expected_revision,omitempty"`
}

// DocWriteResult is kb.put_doc's result (and PUT /api/v1/kb/docs/{id}/content's response).
type DocWriteResult struct {
	ID         DocID     `json:"id"`
	Revision   int64     `json:"revision"`
	Created    bool      `json:"created,omitempty"`
	Unchanged  bool      `json:"unchanged,omitempty"`
	Sensitive  bool      `json:"sensitive,omitempty"`
	Category   string    `json:"category,omitempty"`
	ModifiedAt time.Time `json:"modified_at,omitzero"`
}
