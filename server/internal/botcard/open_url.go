package botcard

import (
	"net/url"
	"strings"
)

// maxOpenURLLen caps the URL carried in a Feishu open_url button (each button repeats the URL across 4 platform
// fields). Longer URLs stay readable in Markdown prose instead of risking card validation failure or blowing up the
// card JSON byte budget.
const maxOpenURLLen = 2048

// normalizeOpenURL validates and normalizes u for Feishu Card JSON 2.0 open_url fields.
// It rejects empty, whitespace/control-containing, non-http(s), hostless, or overly long URLs. In the query string,
// parameter order and valid %XX escapes are preserved (avoiding double-encoding) while unencoded reserved/special
// characters — such as nested "https://" URLs inside a query parameter value — and non-ASCII bytes are percent-encoded.
func normalizeOpenURL(raw string) (string, bool) {
	if raw == "" || len(raw) > maxOpenURLLen*2 {
		return "", false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] == 0x7f {
			return "", false
		}
	}
	p, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(p.Scheme)
	if (scheme != "http" && scheme != "https") || p.Hostname() == "" {
		return "", false
	}

	var b strings.Builder
	b.Grow(len(raw) + 16)
	b.WriteString(scheme)
	b.WriteString("://")
	if p.User != nil {
		b.WriteString(p.User.String())
		b.WriteByte('@')
	}
	b.WriteString(p.Host)

	rawPath := p.RawPath
	if rawPath == "" {
		rawPath = p.EscapedPath()
	}
	if rawPath != "" {
		b.WriteString(percentEncodePreservingEscapes(rawPath, isSafePathByte))
	}

	if p.ForceQuery || p.RawQuery != "" {
		b.WriteByte('?')
		if p.RawQuery != "" {
			b.WriteString(normalizeURLQuery(p.RawQuery))
		}
	}

	if hash := strings.IndexByte(raw, '#'); hash >= 0 {
		b.WriteByte('#')
		b.WriteString(percentEncodePreservingEscapes(raw[hash+1:], isSafeFragmentByte))
	}

	out := b.String()
	if len(out) > maxOpenURLLen {
		return "", false
	}
	p2, err := url.Parse(out)
	if err != nil || (p2.Scheme != "http" && p2.Scheme != "https") || p2.Hostname() == "" {
		return "", false
	}
	return out, true
}

// normalizeURLQuery percent-encodes unsafe characters (including unencoded nested "https://" schemes) in each query
// parameter while preserving parameter order, valueless flags (e.g. "&authuser"), and existing valid %XX escapes.
func normalizeURLQuery(rawQuery string) string {
	segs := strings.Split(rawQuery, "&")
	for i, seg := range segs {
		if eq := strings.IndexByte(seg, '='); eq >= 0 {
			segs[i] = percentEncodePreservingEscapes(seg[:eq], isSafeQueryByte) + "=" +
				percentEncodePreservingEscapes(seg[eq+1:], isSafeQueryByte)
		} else {
			segs[i] = percentEncodePreservingEscapes(seg, isSafeQueryByte)
		}
	}
	return strings.Join(segs, "&")
}

func percentEncodePreservingEscapes(s string, safe func(byte) bool) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) && isHexByte(s[i+1]) && isHexByte(s[i+2]) {
			if b.Len() > 0 {
				b.WriteString(s[i : i+3])
			}
			i += 2
			continue
		}
		if safe(c) {
			if b.Len() > 0 {
				b.WriteByte(c)
			}
			continue
		}
		if b.Len() == 0 {
			b.Grow(len(s) + 16)
			b.WriteString(s[:i])
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
}

func isHexByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func isUnreservedByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

func isSafePathByte(c byte) bool {
	if isUnreservedByte(c) {
		return true
	}
	switch c {
	case '/', '!', '$', '&', '\'', '(', ')', '*', '+', ',', ';', '=', ':', '@':
		return true
	}
	return false
}

func isSafeQueryByte(c byte) bool {
	return isUnreservedByte(c) || c == '+'
}

func isSafeFragmentByte(c byte) bool {
	if isUnreservedByte(c) {
		return true
	}
	switch c {
	case '/', '?', '!', '$', '&', '\'', '(', ')', '*', '+', ',', ';', '=', ':', '@':
		return true
	}
	return false
}
