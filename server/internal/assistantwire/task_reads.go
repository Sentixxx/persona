package assistantwire

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// CapabilityTaskReadRoutes distinguishes a Manager that serves the read routes
	// from one that only understands the Task Kernel wire contract.
	CapabilityTaskReadRoutes = "tasks_read_routes_v1"

	RouteTaskList     = "GET /api/v1/tasks"
	RouteTaskRevision = "GET /api/v1/tasks/revision"
	RouteTaskDetail   = "GET /api/v1/tasks/{id}"
	RouteTaskTimeline = "GET /api/v1/tasks/{id}/timeline"
	RouteTaskImage    = "GET /api/v1/tasks/{id}/images/{image}"

	TaskRevisionHeader           = "X-Persona-Tasks-Revision"
	CodeTaskNotFound             = "task_not_found"
	CodeTaskContractsUnavailable = "tasks_contracts_unavailable"
	CodeTaskRevisionUnavailable  = "task_revision_unavailable"
)

func init() {
	Routes = append(Routes, RouteTaskList, RouteTaskRevision, RouteTaskDetail, RouteTaskTimeline, RouteTaskImage)
}

type TaskRevision struct {
	Revision string `json:"revision"`
}

type TaskLinkID string
type TaskLinkKind string
type TaskLinkDeliveryState string
type TaskLinkRole string

const (
	TaskLinkRoleDelivery  TaskLinkRole = "delivery"
	TaskLinkRoleReference TaskLinkRole = "reference"
	TaskLinkRoleContext   TaskLinkRole = "context"
)

type TaskGateKind string

const (
	TaskGateTodoDone   TaskGateKind = "todo_done"
	TaskGatePRMerged   TaskGateKind = "pr_merged"
	TaskGateManualWait TaskGateKind = "manual_wait"
)

// TaskPage is the shared keyset for both a single manager and the merged list.
type TaskPage struct {
	limit int
	after *taskPageKey
}

type taskPageKey struct {
	UpdatedAt time.Time     `json:"updated_at"`
	Manager   TaskManagerID `json:"manager"`
	ID        TaskID        `json:"id"`
}

func taskKey(t TaskSummary) taskPageKey {
	return taskPageKey{UpdatedAt: t.UpdatedAt, Manager: t.Manager, ID: t.ID}
}

func compareTaskKeys(a, b taskPageKey) int {
	return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.Manager, b.Manager), cmp.Compare(a.ID, b.ID))
}

var errTaskCursor = errors.New("cursor is invalid")

// ReadTaskPage parses a bounded page of the flat list.
func ReadTaskPage(q url.Values) (TaskPage, error) {
	page := TaskPage{limit: 50}
	if q.Has("limit") {
		limit, err := strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 200 {
			return TaskPage{}, errors.New("limit must be an integer from 1 to 200")
		}
		page.limit = limit
	}
	if q.Has("cursor") {
		cursor := q.Get("cursor")
		if len(cursor) > 1024 {
			return TaskPage{}, errTaskCursor
		}
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		var key taskPageKey
		if err != nil || json.Unmarshal(raw, &key) != nil || key.ID == "" || key.Manager == "" || key.UpdatedAt.IsZero() {
			return TaskPage{}, errTaskCursor
		}
		page.after = &key
	}
	return page, nil
}

func TaskPageErrorCode(err error) string {
	if errors.Is(err, errTaskCursor) {
		return "invalid_task_cursor"
	}
	return "invalid_task_limit"
}

// Slice orders the candidates by most recent update, then by manager and task ID.
// For merged pages, more means one or more managers have additional candidates.
func (p TaskPage) Slice(rows []TaskSummary, more bool) ([]TaskSummary, TaskPageCursor) {
	slices.SortFunc(rows, func(a, b TaskSummary) int { return compareTaskKeys(taskKey(a), taskKey(b)) })
	if p.after != nil {
		rows = rows[sort.Search(len(rows), func(i int) bool { return compareTaskKeys(taskKey(rows[i]), *p.after) > 0 }):]
	}
	more = more || len(rows) > p.limit
	rows = rows[:min(len(rows), p.limit)]
	if more && len(rows) != 0 {
		key, _ := json.Marshal(taskKey(rows[len(rows)-1]))
		return rows, TaskPageCursor(base64.RawURLEncoding.EncodeToString(key))
	}
	return rows, ""
}

// TaskTagMatches compares the weak validators accepted by the task reads.
func TaskTagMatches(values []string, tag string) bool {
	for _, value := range values {
		for _, candidate := range strings.Split(value, ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" || strings.TrimPrefix(candidate, "W/") == strings.TrimPrefix(tag, "W/") {
				return true
			}
		}
	}
	return false
}

func TaskListETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `W/"tasks-v1-` + hex.EncodeToString(sum[:16]) + `"`
}
