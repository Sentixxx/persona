package toolcli

import (
	"fmt"
	"strings"
)

const (
	reportMinimalExample = `{"kind":"progress","text":"Summary of progress","evidence":["command output or link"]}`
	reportWaitHint       = `{"waiting_on":"user|external|dependency|date","wait_target":{"kind":"pr|issue|todo|chat|url|time","ref":"..."},"reason":"...","until":"2026-01-01T00:00:00Z"}`
)

func argsMistakeFor(tool string, b []byte) string {
	base := argsMistake(b)
	if base == "" {
		return ""
	}
	if tool == "report_to_supervisor" {
		return fmt.Sprintf(`%s; pass JSON via stdin ("-") (example: %s)`, base, reportMinimalExample)
	}
	return base
}

// enrichToolError appends compact schema/example hints when report_to_supervisor rejects an invalid payload.
func enrichToolError(tool string, code int, msg string) string {
	if tool != "report_to_supervisor" || code != exitFailed || strings.Contains(msg, "example:") {
		return msg
	}
	switch {
	case strings.Contains(msg, "kind must be"):
		return fmt.Sprintf(`%s; valid kind: progress|question|blocked|done; example: %s; tip: pass JSON via "-" (stdin)`, msg, reportMinimalExample)
	case strings.Contains(msg, "text is empty"):
		return fmt.Sprintf(`%s; required fields: %s`, msg, reportMinimalExample)
	case strings.Contains(msg, "wait_state") || strings.Contains(msg, "wait_target") || strings.Contains(msg, "external wait requires"):
		return fmt.Sprintf(`%s; expected wait_state shape: %s`, msg, reportWaitHint)
	case strings.Contains(msg, "phase must be"):
		return fmt.Sprintf(`%s; valid phase: preparing|working|waiting|reviewing|done; example: %s`, msg, reportMinimalExample)
	default:
		return msg
	}
}
