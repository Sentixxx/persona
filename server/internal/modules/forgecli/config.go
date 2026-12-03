package forgecli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/wireids"
)

type mode struct{ name string }

var (
	modeNotify = mode{"notify"}
	modeAdvise = mode{"advise"}
	modeAgent  = mode{"agent"}
)

type provider struct {
	id, title      string
	list, log      []string
	comment        []string
	commentError   error
	timeout        time.Duration
	concurrency    int
	mapping        fieldMapping
	authPatterns   []authPattern
	excludedLogins map[string]bool
	mode           mode
	subscriptions  map[string]sessionRef
}

type sessionRef struct {
	machine wireids.MachineID
	session wireids.SessionID
}

type authPattern struct {
	literal string
	regex   *regexp.Regexp
}

var (
	providerID       = regexp.MustCompile(`^[a-z][a-z0-9]{0,31}$`)
	pathPart         = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9-]*$`)
	placeholderToken = regexp.MustCompile(`\{[a-zA-Z_][a-zA-Z_0-9]*\}`)
	bodyValueFlag    = regexp.MustCompile(`^--[a-zA-Z][a-zA-Z0-9_-]*=\{body\}$`)
)

func parseConfig(raw []byte) ([]provider, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("$: the file must be UTF-8")
	}
	if !json.Valid(raw) {
		var invalid json.RawMessage
		return nil, fmt.Errorf("$: %w", json.Unmarshal(raw, &invalid))
	}
	var problems []error
	root := parseObject(raw, "$", &problems)
	root.rejectUnknown("providers")
	rows := field[[]json.RawMessage](root, "providers", true)
	if len(rows) > 64 {
		root.problem("providers", "must contain at most 64 providers")

	}
	configs := make([]provider, 0, len(rows))
	ids := make(map[string]bool)
	for i, raw := range rows {
		obj := parseObject(raw, fmt.Sprintf("$.providers[%d]", i), &problems)
		if obj.fields == nil {
			continue
		}
		cfg := parseProvider(obj)
		if providerID.MatchString(cfg.id) {
			if ids[cfg.id] {
				obj.problem("id", "duplicate provider id")
			}
			ids[cfg.id] = true
		}
		configs = append(configs, cfg)
	}
	if len(problems) != 0 {
		return nil, errors.Join(problems...)
	}
	return configs, nil
}

func parseProvider(obj configObject) provider {
	obj.rejectUnknown("id", "title", "list_events", "fetch_ci_log", "post_comment", "timeout_seconds", "max_concurrency",
		"mapping", "auth_expired_patterns", "self_logins", "bot_logins", "mode", "session_subscriptions")
	p := provider{
		id: field[string](obj, "id", true), title: field[string](obj, "title", true),
		excludedLogins: make(map[string]bool), subscriptions: make(map[string]sessionRef),
	}
	if !providerID.MatchString(p.id) {
		obj.problem("id", "use 1 to 32 lowercase letters or digits, starting with a letter")
	}
	if !textValue(p.title, 120) {
		obj.problem("title", "use nonblank text of at most 120 characters without control characters")
	}
	p.list, _ = argv(obj, "list_events", true, nil)
	p.log, _ = argv(obj, "fetch_ci_log", false, []string{"{thread}"})
	p.comment, p.commentError = argv(obj, "post_comment", false, []string{"{thread}", "{body}"})
	seconds := field[int](obj, "timeout_seconds", true)
	if seconds < 1 || seconds > 120 {
		obj.problem("timeout_seconds", "must be an integer from 1 to 120")
	} else {
		p.timeout = time.Duration(seconds) * time.Second
	}
	p.concurrency = field[int](obj, "max_concurrency", true)
	if p.concurrency < 1 || p.concurrency > 16 {
		obj.problem("max_concurrency", "must be an integer from 1 to 16")
	}
	switch field[string](obj, "mode", true) {
	case "notify":
		p.mode = modeNotify
	case "advise":
		p.mode = modeAdvise
	case "agent":
		p.mode = modeAgent
	default:
		obj.problem("mode", "must be notify, advise or agent")
	}
	if raw := obj.required("mapping"); raw != nil {
		p.mapping = parseMapping(parseObject(raw, obj.path+".mapping", obj.problems))
	}
	for _, key := range []string{"self_logins", "bot_logins"} {
		for i, login := range arrayItems[string](obj, key, false) {
			if !textValue(login, 256) {
				obj.problem(fmt.Sprintf("%s[%d]", key, i), "must be a nonblank login without control characters")
				continue
			}
			p.excludedLogins[normalizeLogin(login)] = true
		}
	}
	for i, value := range arrayItems[string](obj, "auth_expired_patterns", false) {
		item := fmt.Sprintf("auth_expired_patterns[%d]", i)
		if strings.TrimSpace(value) == "" || len(value) > 1024 {
			obj.problem(item, "must contain 1 to 1024 bytes")
			continue
		}
		if expression, ok := strings.CutPrefix(value, "regex:"); ok {
			r, err := regexp.Compile(expression)
			if err != nil || r.MatchString("") {
				obj.problem(item, "must be a valid regular expression that does not match the empty string")
				continue
			}
			p.authPatterns = append(p.authPatterns, authPattern{regex: r})
		} else {
			p.authPatterns = append(p.authPatterns, authPattern{literal: value})
		}
	}
	for i, raw := range arrayItems[json.RawMessage](obj, "session_subscriptions", false) {
		sub := parseObject(raw, fmt.Sprintf("%s.session_subscriptions[%d]", obj.path, i), obj.problems)
		if sub.fields == nil {
			continue
		}
		sub.rejectUnknown("thread", "machine_id", "session_id")
		thread := field[string](sub, "thread", true)
		machine := field[string](sub, "machine_id", true)
		session := field[string](sub, "session_id", true)
		if !targetValue(thread) {
			sub.problem("thread", "must be a valid thread argument")
		}
		if !textValue(machine, 256) {
			sub.problem("machine_id", "must be a nonblank machine id without control characters")
		}
		if !textValue(session, 256) {
			sub.problem("session_id", "must be a nonblank session id without control characters")
		}
		if _, exists := p.subscriptions[thread]; exists {
			sub.problem("thread", "duplicate subscribed thread")
		}
		p.subscriptions[thread] = sessionRef{machine: wireids.MachineID(machine), session: wireids.SessionID(session)}
	}
	return p
}

func argv(obj configObject, key string, required bool, placeholders []string) ([]string, error) {
	args := arrayItems[string](obj, key, required)
	switch {
	case len(args) == 0:
		if obj.fields[key] != nil {
			obj.problem(key, "must contain 1 to 128 arguments")
		}
		return nil, nil
	case len(args) > 128:
		obj.problem(key, "must contain 1 to 128 arguments")
	}
	endOfOptions := false
	boundBody := false
	var bodyError error
	for i, arg := range args {
		item := fmt.Sprintf("%s[%d]", key, i)
		switch {
		case len(arg) > 4096 || strings.IndexByte(arg, 0) >= 0:
			obj.problem(item, "must fit in 4096 bytes without a NUL")
		case i == 0:
			if !executableName(arg) {
				obj.problem(item, "must name a CLI executable, with no shell or command wrapper")
			}
		case arg == "--":
			endOfOptions = true
		case slices.Contains(placeholders, "{body}") && !endOfOptions && bodyValueFlag.MatchString(arg):
			boundBody = true
		case arg == "{body}" && slices.Contains(placeholders, arg):
			if !endOfOptions {
				const reason = "body must come after '--' or be bound as '--flag={body}'"
				previous := args[i-1]
				if strings.HasPrefix(previous, "-") && !strings.Contains(previous, "=") {
					bodyError = fmt.Errorf("%s.%s: %s", obj.path, item, reason)
				} else {
					obj.problem(item, reason)
				}
			}
		case slices.Contains(placeholders, arg):
			previous := args[i-1]
			if !endOfOptions && (!strings.HasPrefix(previous, "-") || strings.Contains(previous, "=")) {
				obj.problem(item, "placeholder must follow a value flag without '=' or come after '--'")
			}
		case placeholderToken.MatchString(arg):
			obj.problem(item, "placeholders must be supported and occupy a whole argument")
		}
	}
	for _, placeholder := range placeholders {
		if placeholder == "{body}" && boundBody {
			continue
		}
		if !slices.Contains(args[1:], placeholder) {
			obj.problem(key, "must include "+placeholder+" as a whole argument")
		}
	}
	if bodyError != nil {
		return nil, bodyError
	}
	return args, nil
}

func executableName(value string) bool {
	if !textValue(value, 4096) || strings.ContainsAny(value, "{}") || strings.HasPrefix(value, "-") {
		return false
	}
	name := strings.ToLower(filepath.Base(value))
	switch name {
	case "sh", "bash", "dash", "ash", "zsh", "ksh", "mksh", "fish", "csh", "tcsh", "busybox", "toybox",
		"env", "sudo", "doas", "command", "xargs", "nohup", "timeout", "setsid", "nice",
		"cmd", "cmd.exe", "powershell", "powershell.exe", "pwsh", "pwsh.exe", ".", "..", "/":
		return false
	}
	return true
}

func normalizeLogin(value string) string { return strings.ToLower(strings.TrimSpace(value)) }

func textValue(value string, maxBytes int) bool {
	return len(value) <= maxBytes && strings.TrimSpace(value) == value && value != "" &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func targetValue(value string) bool {
	return textValue(value, 1024) && !strings.HasPrefix(value, "-")
}

type configObject struct {
	path     string
	fields   map[string]json.RawMessage
	problems *[]error
}

// parseObject takes one valid JSON value. Reading each field by its token
// reports duplicates even when their values would decode to the same result.
func parseObject(raw json.RawMessage, path string, problems *[]error) configObject {
	obj := configObject{path: path, problems: problems}
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		*problems = append(*problems, fmt.Errorf("%s: must be an object", path))
		return obj
	}
	obj.fields = make(map[string]json.RawMessage)
	for d.More() {
		token, _ := d.Token()
		name := token.(string)
		var value json.RawMessage
		_ = d.Decode(&value)
		if _, ok := obj.fields[name]; ok {
			obj.problem(name, "duplicate field")
			continue
		}
		obj.fields[name] = value
	}
	return obj
}

func (obj configObject) problem(key, message string) {
	path := obj.path + "." + key
	if !pathPart.MatchString(key) && !strings.Contains(key, "[") {
		path = obj.path + "[" + strconv.Quote(key) + "]"
	}
	*obj.problems = append(*obj.problems, fmt.Errorf("%s: %s", path, message))
}

func (obj configObject) rejectUnknown(keys ...string) {
	var unknown []string
	for key := range obj.fields {
		if !slices.Contains(keys, key) {
			unknown = append(unknown, key)
		}
	}
	slices.Sort(unknown)
	for _, key := range unknown {
		obj.problem(key, "unknown field")
	}
}

func (obj configObject) required(key string) json.RawMessage {
	raw := obj.fields[key]
	if raw == nil && obj.fields != nil {
		obj.problem(key, "required field")
	}
	return raw
}

func field[T any](obj configObject, key string, required bool) T {
	raw := obj.fields[key]
	if required {
		raw = obj.required(key)
	}
	var value T
	if raw != nil && (bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, &value) != nil) {
		obj.problem(key, fmt.Sprintf("must be a valid %T", value))
	}
	return value
}

func arrayItems[T any](obj configObject, key string, required bool) []T {
	items := field[[]json.RawMessage](obj, key, required)
	values := make([]T, len(items))
	for i, raw := range items {
		if bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, &values[i]) != nil {
			obj.problem(fmt.Sprintf("%s[%d]", key, i), fmt.Sprintf("must be a valid %T", values[i]))
		}
	}
	return values
}
