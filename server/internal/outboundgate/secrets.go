package outboundgate

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// SecretKind is the kind of secret the scanner found. It is what a refusal names; the value itself is never echoed.
// It is comparable; the zero SecretKind is no secret.
type SecretKind struct{ name string }

// String is the kind's stable name ("github_token"), the suffix of its outbound-gate.kind_* message.
func (k SecretKind) String() string { return k.name }

// The kinds the scanner reports.
var (
	SecretPrivateKey  = SecretKind{"private_key"}
	SecretGitHubToken = SecretKind{"github_token"}
	SecretAPIKey      = SecretKind{"api_key"}
	SecretAWSKey      = SecretKind{"aws_access_key"}
	SecretBearer      = SecretKind{"bearer_token"}
	// SecretKnown is a value the hub itself holds as a secret (its token, an extension's settings, a credential).
	SecretKnown = SecretKind{"known_secret"}
)

// The patterns, in the order the scanner tries them. errreport's scrubber and githubwire.Scrub blank such values in
// logs and reports; this scanner differs in that it must say which kind it found and refuse rather than rewrite, so it
// keeps its own, narrower list (narrow: a false positive blocks a legitimate write).
var patterns = []struct {
	kind SecretKind
	re   *lazyre.Regexp
}{
	// PEM / OpenSSH private key blocks: RSA, EC, DSA, OPENSSH, ENCRYPTED, plain PKCS#8.
	{SecretPrivateKey, lazyre.New(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----`)},
	{SecretGitHubToken, lazyre.New(`\b(?:gh[opsur]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,})\b`)},
	// OpenAI / Anthropic style keys: sk-, sk-proj-, sk-ant-... followed by a long random tail.
	{SecretAPIKey, lazyre.New(`\bsk-(?:[A-Za-z0-9]+-)*[A-Za-z0-9_\-]{20,}`)},
	{SecretAWSKey, lazyre.New(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	// An Authorization header with a long bearer credential; "Bearer <token>" in prose is fine.
	{SecretBearer, lazyre.New(`(?i)\bauthorization\b["']?\s*[:=]\s*["']?bearer\s+[A-Za-z0-9._~+/\-]{20,}=*`)},
}

// ScanSecrets reports the first kind of secret payload carries, and whether it carries one. known are values the hub
// holds as secrets and checks literally wherever they appear. A JSON payload is
// scanned as written and with its strings decoded, so an escape ("\n" in a key block, "-") hides nothing.
func ScanSecrets(payload string, known []string) (SecretKind, bool) {
	decoded, headers := jsonStrings(payload)
	texts := append([]string{payload}, decoded...)
	patternTexts := append(texts, headers...)
	for _, p := range patterns {
		for _, t := range patternTexts {
			if p.re.MatchString(t) {
				return p.kind, true
			}
		}
	}
	for _, k := range known {
		if k == "" {
			continue
		}
		for _, t := range texts {
			if strings.Contains(t, k) {
				return SecretKnown, true
			}
		}
	}
	return SecretKind{}, false
}

// jsonStrings returns decoded JSON strings and reconstructed Authorization headers for pattern scans.
func jsonStrings(payload string) (decoded, headers []string) {
	s := strings.TrimSpace(payload)
	if s == "" || (s[0] != '{' && s[0] != '[' && s[0] != '"') {
		return nil, nil
	}
	if !json.Valid([]byte(s)) {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var walk func(json.Token, string)
	walk = func(token json.Token, header string) {
		switch x := token.(type) {
		case string:
			decoded = append(decoded, x)
			if header != "" {
				headers = append(headers, header+": "+x)
			}
		case json.Delim:
			for dec.More() {
				value, _ := dec.Token()
				key := header
				if x == '{' {
					text := value.(string)
					decoded = append(decoded, text)
					value, _ = dec.Token()
					key = ""
					if strings.EqualFold(text, "authorization") {
						key = text
					}
				}
				walk(value, key)
			}
			_, _ = dec.Token() // closing delimiter
		}
	}
	// Read the pairs in order so repeated keys cannot hide an earlier value.
	root, _ := dec.Token()
	walk(root, "")
	return decoded, headers
}
