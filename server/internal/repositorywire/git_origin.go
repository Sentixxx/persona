package repositorywire

import (
	"crypto/sha256"
	"fmt"
	"net"
	"net/url"
	"path"
	"strings"
)

// CanonicalGitOrigin normalizes a Git network remote into one scheme-less
// host/path form shared by nodes and the manager. It accepts https, http, ssh,
// and git URLs, SCP-style remotes (git@host:owner/repo), and already-canonical
// scheme-less host/path forms (including single-label SSH host aliases, custom
// ports, and optional .git suffixes). It strips URL credentials and default
// ports, preserves custom ports and non-git SSH users via a non-reversible
// digest, and returns "" for local paths, file: remotes, or invalid forms.
func CanonicalGitOrigin(remote string) string {
	if remote == "" || strings.ContainsAny(remote, "\r\n\x00") {
		return ""
	}
	remote = strings.Trim(remote, " ")
	if remote == "" || strings.ContainsAny(remote, " \t?#\\") {
		return ""
	}
	if len(remote) >= 5 && strings.EqualFold(remote[:5], "file:") {
		return ""
	}
	if strings.Contains(remote, "://") {
		return canonicalGitURLOrigin(remote)
	}
	if strings.HasPrefix(remote, "/") || strings.HasPrefix(remote, ".") || strings.HasPrefix(remote, "~") {
		return ""
	}
	if principal, rest, ok := cutCanonicalGitAccount(remote); ok {
		canonical := parseSchemeLessGitOrigin(rest)
		if canonical == "" {
			return ""
		}
		return principal + canonical
	}
	if strings.Contains(remote, "[") {
		return canonicalBracketedGitOrigin(remote)
	}
	if strings.Contains(remote, "::") {
		return ""
	}
	if at := strings.IndexByte(remote, ':'); at > 0 {
		prefix, rest := remote[:at], remote[at+1:]
		if strings.Contains(prefix, "/") || rest == "" {
			return ""
		}
		if !strings.Contains(prefix, "@") {
			if port, repo, ok := strings.Cut(rest, "/"); ok && validRemotePort(port, 1) {
				if host, valid := canonicalGitHost(prefix); valid {
					return formatGitNetworkOrigin(net.JoinHostPort(host, port), repo, "")
				}
			}
			if len(prefix) <= 1 {
				return ""
			}
			host, valid := canonicalGitHost(prefix)
			if !valid {
				return ""
			}
			return formatGitNetworkOrigin(host, rest, "")
		}
		user, rawHost, _ := strings.Cut(prefix, "@")
		if rawHost == "" || strings.Contains(rawHost, "@") {
			return ""
		}
		host, valid := canonicalGitHost(rawHost)
		if !valid {
			return ""
		}
		if user == "" || user == "git" {
			switch host {
			case "ssh.github.com":
				host = "github.com"
			case "altssh.gitlab.com":
				host = "gitlab.com"
			}
		}
		return formatGitNetworkOrigin(host, rest, user)
	}
	return parseSchemeLessGitOrigin(remote)
}

func canonicalGitURLOrigin(remote string) string {
	u, err := url.Parse(remote)
	if err != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(remote, "#") {
		return ""
	}
	if u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "ssh" && u.Scheme != "git" {
		return ""
	}
	rawHost := strings.ToLower(u.Hostname())
	if rawHost == "" || strings.HasPrefix(u.Host, "[") != strings.Contains(rawHost, ":") {
		return ""
	}
	host, valid := canonicalGitHost(rawHost)
	if !valid {
		return ""
	}
	port := u.Port()
	if port != "" && !validRemotePort(port, 1) {
		return ""
	}
	if (u.Scheme == "ssh" && port == "22") ||
		(u.Scheme == "https" && port == "443") ||
		(u.Scheme == "http" && port == "80") ||
		(u.Scheme == "git" && port == "9418") {
		port = ""
	}
	user := ""
	if u.Scheme == "ssh" && u.User != nil {
		user = u.User.Username()
	}
	if u.Scheme == "ssh" && (user == "" || user == "git") {
		if host == "ssh.github.com" && (port == "" || port == "443") {
			host, port = "github.com", ""
		} else if host == "altssh.gitlab.com" && (port == "" || port == "443") {
			host, port = "gitlab.com", ""
		}
	} else if (u.Scheme == "https" || u.Scheme == "http") && host == "www.github.com" {
		host = "github.com"
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return formatGitNetworkOrigin(host, u.Path, user)
}

func canonicalBracketedGitOrigin(remote string) string {
	if strings.HasPrefix(remote, "[") {
		if canonical := parseSchemeLessGitOrigin(remote); canonical != "" {
			return canonical
		}
	}
	prefix, repo, ok := strings.Cut(remote, "]:")
	if !ok || repo == "" {
		return ""
	}
	user, rawHost := "", prefix
	if before, after, hasUser := strings.Cut(prefix, "@"); hasUser {
		if strings.Contains(after, "@") {
			return ""
		}
		user, rawHost = before, after
	}
	if !strings.HasPrefix(rawHost, "[") {
		return ""
	}
	ip := net.ParseIP(rawHost[1:])
	if ip == nil || !strings.Contains(ip.String(), ":") {
		return ""
	}
	return formatGitNetworkOrigin("["+ip.String()+"]", repo, user)
}

func parseSchemeLessGitOrigin(remote string) string {
	if strings.HasPrefix(remote, "[") {
		if addr, repo, ok := strings.Cut(remote, "]/"); ok {
			ip := net.ParseIP(addr[1:])
			if ip == nil || !strings.Contains(ip.String(), ":") {
				return ""
			}
			return formatGitNetworkOrigin("["+ip.String()+"]", repo, "")
		}
		if addr, rest, ok := strings.Cut(remote, "]:"); ok {
			port, repo, hasSlash := strings.Cut(rest, "/")
			ip := net.ParseIP(addr[1:])
			if !hasSlash || ip == nil || !strings.Contains(ip.String(), ":") || !validRemotePort(port, 1) {
				return ""
			}
			return formatGitNetworkOrigin(net.JoinHostPort(ip.String(), port), repo, "")
		}
		return ""
	}
	hostPart, repo, ok := strings.Cut(remote, "/")
	if !ok || hostPart == "" || repo == "" {
		return ""
	}
	rawHost, port := hostPart, ""
	if h, p, hasColon := strings.Cut(hostPart, ":"); hasColon {
		if !validRemotePort(p, 1) {
			return ""
		}
		rawHost, port = h, p
	}
	host, valid := canonicalGitHost(rawHost)
	if !valid || strings.Contains(host, ":") {
		return ""
	}
	if host == "www.github.com" && port == "" {
		host = "github.com"
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	}
	return formatGitNetworkOrigin(host, repo, "")
}

func cutCanonicalGitAccount(remote string) (principal, rest string, ok bool) {
	const prefix = "account-"
	const digestLen = 32
	if len(remote) <= len(prefix)+digestLen+1 || !strings.HasPrefix(remote, prefix) || remote[len(prefix)+digestLen] != '@' {
		return "", "", false
	}
	hexPart := remote[len(prefix) : len(prefix)+digestLen]
	for _, r := range hexPart {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return "", "", false
		}
	}
	return remote[:len(prefix)+digestLen+1], remote[len(prefix)+digestLen+1:], true
}

// canonicalGitHost validates and normalizes a network hostname, IP address, or
// single-label SSH host alias so URL, SCP, and scheme-less forms share the exact
// same host contract and always round-trip.
func canonicalGitHost(host string) (string, bool) {
	host = strings.ToLower(host)
	if host == "" || strings.HasSuffix(host, ".") || len(host) > 253 {
		return "", false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), true
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return "", false
			}
		}
	}
	return host, true
}

func formatGitNetworkOrigin(host, repository, user string) string {
	host = strings.ToLower(host)
	repository = strings.Trim(repository, "/")
	if len(repository) > 4 && repository[len(repository)-5] != '/' && strings.EqualFold(repository[len(repository)-4:], ".git") {
		repository = repository[:len(repository)-4]
	}
	repository = strings.TrimSuffix(repository, "/")
	if host == "" || repository == "" || path.Clean(repository) != repository || strings.ContainsAny(host+repository, " \t\r\n\x00?#\\") {
		return ""
	}
	if host == "github.com" || host == "gitlab.com" {
		repository = strings.ToLower(repository)
	}
	principal := ""
	if user != "" && user != "git" {
		digest := sha256.Sum256([]byte(user))
		principal = fmt.Sprintf("account-%x@", digest[:16])
	}
	return principal + host + "/" + repository
}
