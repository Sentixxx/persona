package decisionformat

import (
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// GroupLabel turns a raw group label (often a full PR/MR URL from pendingDecisionGroups)
// into a concise mobile-friendly heading without mid-URL slicing.
func GroupLabel(raw string) string {
	s := strings.TrimSpace(textfmt.OneLine(raw))
	if s == "" {
		return ""
	}
	prefix := ""
	if i := strings.Index(s, ": http"); i > 0 {
		prefix = strings.TrimSpace(s[:i]) + ": "
		s = strings.TrimSpace(s[i+2:])
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			segs := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
			n := len(segs)
			switch {
			case n >= 4 && segs[n-2] == "merge_requests":
				repoSegs := segs[:n-2]
				if len(repoSegs) > 0 && repoSegs[len(repoSegs)-1] == "-" {
					repoSegs = repoSegs[:len(repoSegs)-1]
				}
				if len(repoSegs) >= 2 {
					return ClipWordSafe(prefix+repoSegs[len(repoSegs)-2]+"/"+repoSegs[len(repoSegs)-1]+" !"+segs[n-1], 60)
				}
			case n >= 4 && (segs[n-2] == "pull" || segs[n-2] == "issues"):
				repoSegs := segs[:n-2]
				if len(repoSegs) > 0 && repoSegs[len(repoSegs)-1] == "-" {
					repoSegs = repoSegs[:len(repoSegs)-1]
				}
				if len(repoSegs) >= 2 {
					return ClipWordSafe(prefix+repoSegs[len(repoSegs)-2]+"/"+repoSegs[len(repoSegs)-1]+" #"+segs[n-1], 60)
				}
			case n > 0:
				return ClipWordSafe(prefix+u.Host+"/…/"+segs[n-1], 60)
			default:
				return ClipWordSafe(prefix+u.Host, 60)
			}
		}
	}
	return ClipWordSafe(prefix+s, 60)
}
