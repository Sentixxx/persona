package forgecli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

type fieldMapping struct {
	items, id, repo, author, updatedAt, url, kind, thread []string
}

func parseMapping(obj configObject) fieldMapping {
	obj.rejectUnknown("items", "id", "repo", "author", "updated_at", "url", "kind", "thread")
	return fieldMapping{
		items: parsePathField(obj, "items", true), id: parsePathField(obj, "id", false),
		repo: parsePathField(obj, "repo", false), author: parsePathField(obj, "author", false),
		updatedAt: parsePathField(obj, "updated_at", false), url: parsePathField(obj, "url", false),
		kind: parsePathField(obj, "kind", false), thread: parsePathField(obj, "thread", false),
	}
}

func parsePathField(obj configObject, key string, items bool) []string {
	if obj.fields == nil {
		return nil
	}
	value := field[string](obj, key, true)
	parts, ok := parsePath(value, items)
	if !ok {
		want := "a field path such as .repo.full_name"
		if items {
			want = "a root array path such as $[*] or $.items[*]"
		}
		obj.problem(key, "must be "+want)
	}
	return parts
}

func parsePath(path string, items bool) ([]string, bool) {
	if items {
		if !strings.HasPrefix(path, "$") || !strings.HasSuffix(path, "[*]") {
			return nil, false
		}
		path = strings.TrimSuffix(path[1:], "[*]")
		if path == "" {
			return nil, true
		}
	}
	if len(path) > 512 || !strings.HasPrefix(path, ".") {
		return nil, false
	}
	parts := strings.Split(path[1:], ".")
	for _, part := range parts {
		if !pathPart.MatchString(part) {
			return nil, false
		}
	}
	return parts, true
}

func atPath(value any, path []string) any {
	for _, key := range path {
		object, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = object[key]
	}
	return value
}

type event struct {
	ID        string    `json:"id"`
	Repo      string    `json:"repo"`
	Author    string    `json:"author"`
	UpdatedAt time.Time `json:"updated_at"`
	URL       string    `json:"url"`
	Kind      string    `json:"kind"`
	Thread    string    `json:"thread"`
}

func readEvents(raw []byte, fields fieldMapping) ([]event, error) {
	if !json.Valid(raw) {
		return nil, errors.New("list_events did not return one valid JSON value")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, errors.New("list_events returned invalid JSON")
	}
	rows, ok := atPath(root, fields.items).([]any)
	if !ok {
		return nil, errors.New("mapping.items did not select an array")
	}
	events := make([]event, 0, len(rows))
	for i, row := range rows {
		e, err := readEvent(row, fields)
		if err != nil {
			return nil, fmt.Errorf("event [%d]: %w", i, err)
		}
		events = append(events, e)
	}
	return events, nil
}

func readEvent(row any, fields fieldMapping) (event, error) {
	var e event
	id := atPath(row, fields.id)
	if number, ok := id.(json.Number); ok {
		id = number.String()
	}
	e.ID, _ = id.(string)
	e.Repo, _ = atPath(row, fields.repo).(string)
	e.Author, _ = atPath(row, fields.author).(string)
	e.URL, _ = atPath(row, fields.url).(string)
	e.Kind, _ = atPath(row, fields.kind).(string)
	e.Thread, _ = atPath(row, fields.thread).(string)
	timestamp, _ := atPath(row, fields.updatedAt).(string)
	var err error
	e.UpdatedAt, err = time.Parse(time.RFC3339Nano, timestamp)
	switch {
	case !textValue(e.ID, 256):
		return e, errors.New("mapping.id must select a nonblank string or number")
	case !textValue(e.Repo, 1024):
		return e, errors.New("mapping.repo must select nonblank text")
	case !textValue(e.Author, 256):
		return e, errors.New("mapping.author must select a nonblank login")
	case err != nil || e.UpdatedAt.IsZero() || e.UpdatedAt.UTC().Year() < 1 || e.UpdatedAt.UTC().Year() > 9999:
		return e, errors.New("mapping.updated_at must select an RFC 3339 timestamp")
	case !eventURL(e.URL):
		return e, errors.New("mapping.url must select an HTTP or HTTPS URL without credentials")
	case !textValue(e.Kind, 120):
		return e, errors.New("mapping.kind must select nonblank text")
	case !targetValue(e.Thread):
		return e, errors.New("mapping.thread must select a valid thread argument")
	}
	e.UpdatedAt = e.UpdatedAt.UTC()
	return e, nil
}

func eventURL(value string) bool {
	if !textValue(value, 2048) {
		return false
	}
	u, err := url.Parse(value)
	return err == nil && u.Hostname() != "" && u.User == nil && (u.Scheme == "https" || u.Scheme == "http")
}

func (p provider) filtered(e event) bool {
	login := normalizeLogin(e.Author)
	return p.excludedLogins[login] || strings.HasSuffix(login, "[bot]")
}

type delivery struct{ name string }

var (
	deliverNotice  = delivery{"notice"}
	deliverAdvice  = delivery{"advice"}
	deliverSession = delivery{"session"}
)

func route(m mode, subscribed bool) delivery {
	switch {
	case m == modeNotify:
		return deliverNotice
	case m == modeAgent && subscribed:
		return deliverSession
	default:
		return deliverAdvice
	}
}
