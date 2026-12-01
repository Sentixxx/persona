// Package repository checks repository metadata for the assistant. Its shared
// identity and task binding contract remains available through type aliases.
package repository

import (
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/repositorywire"
)

type Identity = repositorywire.Identity

var ErrRemote = repositorywire.ErrRemote

const ReferenceProvider = repositorywire.ReferenceProvider

func Parse(remote, provider string) (Identity, error) { return repositorywire.Parse(remote, provider) }

func ParseReference(remote string) (Identity, error) { return repositorywire.ParseReference(remote) }

// ValidAgentCheckURL validates a link the user can open as evidence. No server request is made to it.
func ValidAgentCheckURL(raw string) bool {
	if len(raw) > 2048 || strings.Contains(raw, "\\") || strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || strings.HasSuffix(u.Host, ":") {
		return false
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") != strings.Contains(host, ":") ||
		(strings.Contains(host, ":") && net.ParseIP(host) == nil) {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	// A fragment can carry credentials too, for example an OAuth access token. Ordinary anchors are allowed.
	for _, part := range []string{u.RawQuery, u.EscapedFragment()} {
		params, err := url.ParseQuery(part)
		if err != nil {
			return false
		}
		for key := range params {
			key = strings.ToLower(key)
			if slices.Contains(credentialKeys, key) {
				return false
			}
			switch key {
			case "sig", "auth_token", "client_secret", "x-amz-credential", "x-amz-signature", "x-amz-security-token", "x-goog-signature":
				return false
			}
		}
	}
	return true
}
