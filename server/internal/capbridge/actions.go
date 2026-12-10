package capbridge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/component"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func validID(id string) bool {
	return id != "" && len(id) <= 256 && utf8.ValidString(id) && id != "." && id != ".." &&
		!strings.ContainsFunc(id, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) })
}

func validSlotID(id string) bool {
	return validID(id) && !strings.ContainsAny(id, "/\\")
}

func (b *bridge) action(w http.ResponseWriter, r *http.Request) {
	domain, action := r.PathValue("domain"), r.PathValue("action")
	ctx := r.Context()
	topic := treeChanged
	var result json.RawMessage
	var err error
	var notifyUrgent bool
	switch domain + "/" + action {
	case "pools/slot", "pools/toggle":
		topic = poolsChanged
		var input struct {
			Slot    string                 `json:"slot_id"`
			Pool    *proto.ExecutionPoolID `json:"pool_id"`
			Enabled *bool                  `json:"enabled"`
		}
		if !decode(w, r, &input) {
			return
		}
		if !validSlotID(input.Slot) || input.Pool != nil && *input.Pool != "" && !validSlotID(string(*input.Pool)) ||
			action == "slot" && (input.Pool == nil || input.Enabled != nil) || action == "toggle" && input.Enabled == nil {
			badAction(w)
			return
		}
		err = b.backend.SetSlot(ctx, input.Slot, input.Pool, input.Enabled)
	case "tree/spawn":
		var input struct {
			proto.SessionTreeSpawnRequest
			Notify bool `json:"notify"`
		}
		if !decode(w, r, &input) {
			return
		}
		if !validSlotID(input.ParentMachineID) || !validID(input.ParentSessionID) {
			badAction(w)
			return
		}
		notifyUrgent = input.Notify
		result, err = b.backend.Spawn(ctx, input.SessionTreeSpawnRequest)
	case "tree/resume", "tree/retry", "tree/approve":
		var input struct {
			proto.SessionTreeResumeRequest
			Pool           proto.ExecutionPoolID `json:"pool_id"`
			Prompt         string                `json:"prompt"`
			IdempotencyKey string                `json:"idempotency_key"`
			Notify         bool                  `json:"notify"`
		}
		if !decode(w, r, &input) {
			return
		}
		ref := input.SessionTreeResumeRequest
		if !validSlotID(ref.Machine) || !validID(ref.Session) ||
			input.Pool != "" && !validSlotID(string(input.Pool)) {
			badAction(w)
			return
		}
		notifyUrgent = input.Notify
		switch action {
		case "resume":
			result, err = b.backend.Resume(ctx, ref)
		case "retry":
			result, err = b.backend.Retry(ctx, ref, input.Pool, input.Prompt, input.IdempotencyKey)
		case "approve":
			result, err = b.backend.Approve(ctx, ref)
		}
	case "tree/notify-test":
		b.notifyTest(w, r)
		return
	default:
		apierr.WriteCode(w, http.StatusNotFound, "unknown_action", i18n.Err("cap-workspace.unknown_action"))
		return
	}
	if err != nil {
		writeActionError(w, err)
		return
	}
	b.changed(topic, map[string]string{"action": action})
	if notifyUrgent {
		b.maybeNotify(r, result)
	}
	apierr.WriteJSON(w, map[string]any{"ok": true, "result": result})
}

func badAction(w http.ResponseWriter) {
	apierr.WriteCode(w, http.StatusBadRequest, "invalid_action", i18n.Err("cap-workspace.invalid_action"))
}

func writeActionError(w http.ResponseWriter, err error) {
	status, code := http.StatusBadGateway, "workspace_upstream"
	switch {
	case errors.Is(err, ErrUnavailable), statusIs(err, http.StatusServiceUnavailable):
		status, code = http.StatusServiceUnavailable, "workspace_unavailable"
	case statusIs(err, http.StatusNotFound):
		status, code = http.StatusNotFound, "workspace_not_found"
	case statusIs(err, http.StatusConflict):
		status, code = http.StatusConflict, "workspace_conflict"
	case statusIs(err, http.StatusBadRequest), statusIs(err, http.StatusUnprocessableEntity):
		status, code = http.StatusBadRequest, "invalid_action"
	}
	apierr.WriteCode(w, status, code, i18n.Err("cap-workspace."+code))
}

func validNotifyRoute(route string) bool {
	if len(route) > 256 || strings.Contains(route, "#") || strings.Contains(route, "?") {
		return false
	}
	if !strings.HasPrefix(route, "/") || strings.Contains(route, "//") || strings.Contains(route, "..") ||
		strings.ContainsFunc(route, func(r rune) bool { return r == '\\' || unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return false
	}
	decoded, err := url.PathUnescape(route)
	if err != nil || !utf8.ValidString(decoded) || strings.Contains(decoded, "//") || strings.Contains(decoded, "..") ||
		strings.ContainsFunc(decoded, func(r rune) bool { return r == '\\' || unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return false
	}
	if slices.ContainsFunc(workspaceTabs, func(tab workspaceTab) bool { return tab.Path == route }) {
		return true
	}
	// Allow node-level deep links (/w/session_trees/<entity-ref> or /w/tree/<entity-ref>).
	for _, p := range []string{"/w/session_trees/", "/w/tree/"} {
		if rest, ok := strings.CutPrefix(decoded, p); ok {
			address, sessionID, _ := strings.Cut(strings.TrimPrefix(rest, "session:"), "/")
			return strings.HasPrefix(rest, "session:") && validSlotID(address) && validID(sessionID)
		}
	}
	return false
}

func (b *bridge) notifyTest(w http.ResponseWriter, r *http.Request) {
	var in component.NotifyRequest
	if !decode(w, r, &in) {
		return
	}
	lang := i18n.From(r.Context())
	in.Route = cmp.Or(in.Route, "/w/session_trees")
	in.Title = cmp.Or(strings.TrimSpace(in.Title), label(lang, "test_notification"))
	if !validNotifyRoute(in.Route) || utf8.RuneCountInString(in.Title) > 120 || utf8.RuneCountInString(in.Body) > 1000 {
		badAction(w)
		return
	}
	if b.notify == nil {
		writeActionError(w, ErrUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := b.notify(ctx, in)
	if err != nil {
		writeActionError(w, err)
		return
	}
	b.changed(treeChanged, map[string]string{"action": "notify-test"})
	apierr.WriteJSON(w, map[string]any{"ok": true, "notification": result})
}

func (b *bridge) maybeNotify(r *http.Request, result json.RawMessage) {
	if b.notify == nil {
		return
	}
	var out struct {
		Node proto.SessionTreeNode `json:"node"`
	}
	if json.Unmarshal(result, &out) != nil || out.Node.SessionID == "" {
		return
	}
	status := treeStatus(proto.SessionTreeView{Node: out.Node})
	switch status {
	case "in_review", "needs_you", "blocked", "error":
		lang := i18n.From(r.Context())
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		title := []rune(treeTitle(lang, out.Node, nil))
		route := "/w/session_trees"
		if nodeRoute := "/w/session_trees/" + url.PathEscape(string(out.Node.EntityRef())); validNotifyRoute(nodeRoute) {
			route = nodeRoute
		}
		_, _ = b.notify(ctx, component.NotifyRequest{
			Title: string(title[:min(len(title), 120)]), Body: label(lang, status), Route: route,
		})
	}
}
