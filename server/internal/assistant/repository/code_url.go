package repository

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// isValidGitHubSegment reports whether a decoded GitHub owner or repository segment is safe and valid.
func isValidGitHubSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}

// NormalizeGitHubTaskURL normalizes a GitHub PR or Issue URL to canonical form:
// https://github.com/<owner>/<repo>/(pull|issues)/<num> (decoded and lowercased owner/repo, stripped query/fragment/trailing slash).
func NormalizeGitHubTaskURL(raw string) (canonical, kind string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimRight(trimmed, ".,;:!?)]}>\"'，。；：！）》」』") // i18n-ignore: URL punctuation, not displayed text
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return "", "", false
	}
	host := strings.ToLower(u.Hostname())
	if host != "github.com" && host != "www.github.com" {
		return "", "", false
	}
	rawParts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if len(rawParts) < 4 {
		return "", "", false
	}
	parts := make([]string, len(rawParts))
	for i, rawSeg := range rawParts {
		dec, err := url.PathUnescape(rawSeg)
		if err != nil || dec == "" || strings.ContainsAny(dec, "/\\\x00") {
			return "", "", false
		}
		parts[i] = dec
	}
	owner, repo := strings.ToLower(parts[0]), strings.ToLower(parts[1])
	if !isValidGitHubSegment(owner) || !isValidGitHubSegment(repo) {
		return "", "", false
	}
	seg := strings.ToLower(parts[2])
	n, err := strconv.ParseUint(parts[3], 10, 64)
	if err != nil || n == 0 {
		return "", "", false
	}
	switch seg {
	case "pull":
		if len(parts) > 4 {
			switch strings.ToLower(parts[4]) {
			case "files", "commits", "checks", "changes":
			default:
				return "", "", false
			}
		}
		return fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, n), "pull_request", true
	case "issues":
		if len(parts) != 4 {
			return "", "", false
		}
		return fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, n), "issue", true
	default:
		return "", "", false
	}
}

func NormalizeTaskLinkURL(raw string) (canonical, kind string, ok bool) {
	if canonical, kind, ok := NormalizeGitHubTaskURL(raw); ok {
		return canonical, kind, true
	}
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimRight(trimmed, ".,;:!?)]}>\"'，。；：！）》」』") // i18n-ignore: URL punctuation, not displayed text
	if trimmed == "" || len(trimmed) > 2048 {
		return "", "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Host == "" {
		return "", "", false
	}
	u.RawQuery, u.ForceQuery = "", false
	u.Fragment, u.RawFragment = "", ""
	if strings.EqualFold(u.Hostname(), "www.gitlab.com") && u.Port() == "" {
		u.Host = "gitlab.com"
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/")
	}
	if u.RawPath == "" && u.Host == "gitlab.com" && !strings.Contains(u.Path, "/-/") {
		if prefix, number, found := strings.Cut(u.Path, "/issues/"); found {
			u.Path = prefix + "/-/issues/" + number
		}
	}
	if _, link, err := ParseTaskLink(u.String()); err == nil {
		return link.CanonicalURL, link.Kind, true
	}
	if u.RawPath != "" {
		return "", "", false
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	for i := len(parts) - 1; i >= 3; i-- {
		seg := strings.ToLower(parts[i-1])
		switch seg {
		case "merge_requests", "pulls", "pull-requests", "pull":
		default:
			continue
		}
		if _, err := strconv.ParseUint(parts[i], 10, 64); err != nil {
			continue
		}
		if i+1 < len(parts) {
			switch strings.ToLower(parts[i+1]) {
			case "diffs", "diff", "commits", "pipelines", "checks", "changes", "files", "overview", "activity", "notes":
				u.Path = "/" + strings.Join(parts[:i+1], "/")
				if _, link, err := ParseTaskLink(u.String()); err == nil {
					return link.CanonicalURL, link.Kind, true
				}
			}
		}
		break
	}
	return "", "", false
}
