package assistant

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// kbDocSensitive reports whether a document carries sensitive information (explicit flag or a sensitive category).
func kbDocSensitive(sensitive bool, category string) bool {
	return sensitive || kbwire.IsSensitiveCategory(category)
}

func kbDocInfoUse(sensitive bool, category string) infoUse {
	if !kbDocSensitive(sensitive, category) {
		return infoUse{Known: true}
	}
	if cats, ok := normalCategories([]string{category}); ok && len(cats) > 0 {
		return infoUse{Categories: cats, Known: true}
	}
	// Explicitly sensitive without a known information category: only owner-trusted extensions may read.
	return infoUse{Known: false}
}

func kbDocHiddenForGrant(grant extensionGrant, sensitive bool, category string) bool {
	if !kbDocSensitive(sensitive, category) {
		return false
	}
	return usage(kbDocInfoUse(sensitive, category), sceneExtension, grant) == usageDeny
}

func (s *Service) kbRPCReaderGrant(ctx context.Context) extensionGrant {
	ext := strings.TrimSpace(assistantwire.EntriesReader(ctx))
	if ext == "" {
		return extensionGrant{}
	}
	return s.extensionGrantOf(ctx, ext)
}

func kbDocIDFromRel(rel string) (string, bool) {
	p := filepath.ToSlash(rel)
	rest, ok := strings.CutPrefix(p, kb.KindDoc+"/")
	if !ok || strings.Contains(rest, "/") {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, ".json")
	return id, ok && id != ""
}

func kbDocSkipPath(e *kb.Engine, hide func(sensitive bool, category string) bool) func(rel string) bool {
	return func(rel string) bool {
		id, ok := kbDocIDFromRel(rel)
		if !ok {
			return false
		}
		it, exists := e.Store.Item(kb.KindDoc, id)
		if !exists {
			return false
		}
		return hide(it.Sensitive, it.Category)
	}
}
