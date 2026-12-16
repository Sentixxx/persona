package teamadapt

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/team"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// ParseDirectives returns either the entire validated turn or all its correction messages.
// Indices are zero-based. Unknown fields are ignored, including fields for other operations.
func ParseDirectives(raw string, allowNew bool) ([]Record, []error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil || envelope == nil {
		return nil, []error{errors.New("control must be a valid JSON object")}
	}
	var problems []error
	var version int
	if json.Unmarshal(envelope["v"], &version) != nil || version != 1 {
		problems = append(problems, errors.New("v must be the integer 1"))
	}
	var entries []json.RawMessage
	if json.Unmarshal(envelope["directives"], &entries) != nil || entries == nil {
		return nil, append(problems, errors.New("directives must be an array"))
	}
	if len(entries) > 4 {
		problems = append(problems, errors.New("directives must contain at most 4 entries"))
	}
	seen := make(map[team.DirectiveID]bool)
	records := make([]Record, 0, min(4, len(entries)))
	for index, entry := range entries {
		check := directiveCheck{at: fmt.Sprintf("directives[%d]", index)}
		if json.Unmarshal(entry, &check.fields) != nil || check.fields == nil {
			problems = append(problems, fmt.Errorf("%s must be an object", check.at))
			continue
		}
		var record Record
		if rawID, ok := check.field("id", ""); ok {
			id, failure := outcome.Unpack(team.ParseDirectiveID(rawID))
			if failure != nil {
				check.report("id", "must match ^[A-Za-z0-9_-]{1,32}$")
			} else {
				record.ID = id.Wire()
				check.at += " (id=" + record.ID + ")"
				if seen[id] {
					check.report("id", "must be unique within this turn")
				}
				seen[id] = true
			}
		}
		if op, ok := check.field("op", ""); ok {
			record.Op = op
			switch op {
			case "delegate":
				check.delegate(&record, allowNew)
			case "ask_user":
				check.question(&record)
			case "cancel", "todo":
				check.report("op", op+" is not supported yet in Phase 1")
			default:
				check.report("op", "unknown operation, expected delegate or ask_user")
			}
		}
		problems = append(problems, check.problems...)
		if len(problems) == 0 {
			records = append(records, record)
		}
	}
	if len(problems) != 0 {
		return nil, problems
	}
	return records, nil
}

type directiveCheck struct {
	at       string
	fields   map[string]json.RawMessage
	problems []error
}

func (check *directiveCheck) report(field, message string) {
	check.problems = append(check.problems, fmt.Errorf("%s.%s: %s", check.at, field, message))
}

func (check *directiveCheck) field(name, fallback string) (string, bool) {
	raw, present := check.fields[name]
	if !present {
		return fallback, true
	}
	var value *string
	if json.Unmarshal(raw, &value) != nil || value == nil {
		check.report(name, "must be a string")
		return "", false
	}
	return *value, true
}

func (check *directiveCheck) text(name string, limit int, required bool) string {
	value, ok := check.field(name, "")
	if !ok {
		return ""
	}
	if required {
		value = strings.TrimSpace(value)
		if value == "" {
			check.report(name, "must not be blank")
		}
	}
	if utf8.RuneCountInString(value) > limit {
		check.report(name, fmt.Sprintf("must contain at most %d characters", limit))
	}
	return value
}

func (check *directiveCheck) delegate(record *Record, allowNew bool) {
	record.Brief = check.text("brief", 8000, true)
	if route, ok := check.field("route", ""); ok {
		record.Route = route
		if !team.ParseRoute(route, allowNew).IsOk() {
			if !allowNew {
				check.report("route", "Phase 1 can only delegate to main or project:<id> (id must match ^[A-Za-z0-9._:/-]{1,128}$)")
			} else {
				check.report("route", "expected main, project:<id> with id matching ^[A-Za-z0-9._:/-]{1,128}$, or a slug matching ^[a-z0-9][a-z0-9._/-]{0,63}$")
			}
		}
	}
	if reuse, ok := check.field("reuse", "auto"); ok {
		record.Reuse = reuse
		if !team.ParseReuse(reuse).IsOk() {
			check.report("reuse", "expected auto, new or route:<route_id> with a nonblank ID of at most 64 characters")
		}
	}
	if intent, ok := check.field("intent", "chat"); ok {
		record.Intent = intent
		if !team.ParseIntent(intent).IsOk() {
			check.report("intent", "expected readonly, write, ops or chat")
		}
	}
	record.Project = check.text("project", 128, false)
	record.TodoID = check.text("todo_id", 128, false)
}

func (check *directiveCheck) question(record *Record) {
	record.Question = check.text("question", 2000, true)
	raw, present := check.fields["options"]
	if !present {
		return
	}
	var options []json.RawMessage
	if json.Unmarshal(raw, &options) != nil || options == nil {
		check.report("options", "must be an array")
		return
	}
	if len(options) > 6 {
		check.report("options", "must contain at most 6 entries")
	}
	seen := make(map[string]bool)
	for index, option := range options {
		field := fmt.Sprintf("options[%d]", index)
		var value *string
		if json.Unmarshal(option, &value) != nil || value == nil {
			check.report(field, "must be a string")
			continue
		}
		text := strings.TrimSpace(*value)
		if text == "" || utf8.RuneCountInString(text) > 200 {
			check.report(field, "must contain 1 to 200 characters after trimming")
		}
		if seen[text] {
			check.report(field, "must be unique after trimming")
		}
		seen[text] = true
		record.Options = append(record.Options, text)
	}
}

// Key binds a validated directive to its originating conversation and turn.
func Key(conversation string, turn int64, id string) (Record, error) {
	if conversation == "" || !team.ParseDirectiveID(id).IsOk() {
		return Record{}, errors.New("expected a conversation and a valid directive ID")
	}
	return Record{Conversation: conversation, Turn: turn, ID: id,
		Key: "teamdir:" + conversation + ":" + strconv.FormatInt(turn, 10) + ":" + id}, nil
}

// ParseKey reads the two rightmost separators so conversation IDs may contain colons.
func ParseKey(raw string) (Record, error) {
	body, ok := strings.CutPrefix(raw, "teamdir:")
	last := strings.LastIndexByte(body, ':')
	if ok && last > 0 {
		if split := strings.LastIndexByte(body[:last], ':'); split > 0 {
			if turn, err := strconv.ParseInt(body[split+1:last], 10, 64); err == nil {
				if record, err := Key(body[:split], turn, body[last+1:]); err == nil && record.Key == raw {
					return record, nil
				}
			}
		}
	}
	return Record{}, errors.New("invalid team directive key, expected teamdir:<conversation>:<turn>:<id>")
}
