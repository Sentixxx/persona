package extmgr

import (
	"encoding/json"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/quota"
)

// The calls the manager makes into an extension process for widgets, component pages and gateway quotas. Their
// payloads use this package's own types (extension.UIParams, pageNative with its snapshot decoding), so the
// descriptors stay here rather than in extwire; the field order of each struct keeps the wire the untyped maps wrote
// (encoding/json sorted their keys).
const (
	methodUIRender     = "ui.render"
	methodUIPageMount  = "ui.page.mount"
	methodUIPageResume = "ui.page.resume"
	methodUIPageSnap   = "ui.page.snapshot"
	methodUIPageEvent  = "ui.page.event"
	methodQuotaQuery   = "quota.query"
)

var (
	// uiRenderMethod draws a widget; the view is decoded and fitted by the caller.
	uiRenderMethod     = buswire.Method[extension.UIParams, json.RawMessage]{Name: methodUIRender}
	uiPageMountMethod  = buswire.Method[uiPageMountParams, pageNative]{Name: methodUIPageMount}
	uiPageResumeMethod = buswire.Method[extwire.UIPageSessionParams, pageNative]{Name: methodUIPageResume}
	uiPageSnapMethod   = buswire.Method[extwire.UIPageSessionParams, pageNative]{Name: methodUIPageSnap}
	uiPageEventMethod  = buswire.Method[uiPageEventParams, uiPageEventReply]{Name: methodUIPageEvent}
	// quotaQueryMethod's params are already namespaced for the contribution (extension.Targeted).
	quotaQueryMethod = buswire.Method[json.RawMessage, quotaQueryReply]{Name: methodQuotaQuery}
)

// uiPageMountParams mounts a component page session; transport is "stream" or, for an old app, "snapshot".
type uiPageMountParams struct {
	Params    extension.UIParams `json:"params"`
	Session   string             `json:"session"`
	Transport string             `json:"transport"`
}

// uiPageEventParams hands one app event to the page, with a fresh ticket.
type uiPageEventParams struct {
	Interaction uiPageInteraction `json:"interaction"`
	Session     string            `json:"session"`
	Ticket      string            `json:"ticket"`
}

// uiPageInteraction is the event against the native render revision it was made on.
type uiPageInteraction struct {
	ActionID   string             `json:"actionId"`
	EventID    string             `json:"eventId"`
	Generation string             `json:"generation"`
	Key        string             `json:"key"`
	Values     wire.UIStreamValue `json:"values"`
	Version    int64              `json:"version"`
}

// uiPageEventReply is the page's answer: its snapshot, "accepted" or not, and a presentation result.
type uiPageEventReply struct {
	Snapshot pageNative      `json:"snapshot"`
	Status   string          `json:"status"`
	Result   json.RawMessage `json:"result"`
}

// quotaQueryReply is a gateway extension's answer to quota.query.
type quotaQueryReply struct {
	Report quota.Report `json:"report"`
}
