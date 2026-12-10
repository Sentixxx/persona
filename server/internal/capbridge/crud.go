package capbridge

import (
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/execpoolhost"
	"github.com/nwverse/persona/server/internal/proto"
)

// NodeStateUpdate records lifecycle state. Hibernated records an already stopped
// session in a local tree so a subsequent resume can reopen it.
type NodeStateUpdate struct {
	proto.SessionTreeStateRequest
	Hibernated *bool `json:"hibernated,omitempty"`
}

func (b *bridge) poolCatalog(w http.ResponseWriter, r *http.Request) {
	out, err := b.backend.Pools(r.Context())
	if err != nil {
		writeActionError(w, err)
		return
	}
	apierr.WriteJSON(w, out)
}

func (b *bridge) writePool(w http.ResponseWriter, r *http.Request) {
	id := proto.ExecutionPoolID(r.PathValue("id"))
	if !execpoolhost.ValidPoolID(string(id)) {
		badAction(w)
		return
	}
	var err error
	if r.Method == http.MethodDelete {
		err = b.backend.DeletePool(r.Context(), id)
	} else {
		var pool *proto.ExecutionPoolConfig
		if !decode(w, r, &pool) {
			return
		}
		if pool == nil || pool.ID != "" && pool.ID != id {
			badAction(w)
			return
		}
		pool.ID = id
		err = b.backend.SavePool(r.Context(), *pool)
	}
	b.finishMutation(w, poolsChanged, r.Method, nil, err)
}

func (b *bridge) readTree(w http.ResponseWriter, r *http.Request) {
	ctx, q := r.Context(), r.URL.Query()
	if !q.Has("machine_id") && !q.Has("session_id") {
		tree, err := b.backend.Tree(ctx)
		if err != nil {
			writeActionError(w, err)
			return
		}
		apierr.WriteJSON(w, tree)
		return
	}
	ref := proto.SessionTreeResumeRequest{Machine: q.Get("machine_id"), Session: q.Get("session_id")}
	if !validSlotID(ref.Machine) || !validID(ref.Session) {
		badAction(w)
		return
	}
	node, err := b.backend.Node(ctx, ref)
	if err != nil {
		writeActionError(w, err)
		return
	}
	apierr.WriteJSON(w, node)
}

func (b *bridge) writeTree(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var out json.RawMessage
	var err error
	switch r.Pattern {
	case "POST " + api + "/tree/roots":
		var in proto.SessionTreeRootRequest
		if !decode(w, r, &in) {
			return
		}
		if !validSlotID(in.MachineID) || !validID(in.SessionID) {
			badAction(w)
			return
		}
		out, err = b.backend.Root(ctx, in)
	case "PUT " + api + "/tree/config":
		var in proto.SessionTreeConfigRequest
		if !decode(w, r, &in) {
			return
		}
		if !validSlotID(in.MachineID) || !validID(in.SessionID) {
			badAction(w)
			return
		}
		out, err = b.backend.ConfigureNode(ctx, in)
	case "PUT " + api + "/tree/state":
		var in NodeStateUpdate
		if !decode(w, r, &in) {
			return
		}
		if !validSlotID(in.MachineID) || !validID(in.SessionID) || !in.State.Valid() {
			badAction(w)
			return
		}
		out, err = b.backend.SetNodeState(ctx, in)
	case "DELETE " + api + "/tree":
		q := r.URL.Query()
		ref := proto.SessionTreeResumeRequest{Machine: q.Get("machine_id"), Session: q.Get("session_id")}
		if !validSlotID(ref.Machine) || !validID(ref.Session) {
			badAction(w)
			return
		}
		err = b.backend.DeleteNode(ctx, ref)
	}
	b.finishMutation(w, treeChanged, r.Method, out, err)
}

func (b *bridge) finishMutation(w http.ResponseWriter, topic, action string, result json.RawMessage, err error) {
	if err != nil {
		writeActionError(w, err)
		return
	}
	b.changed(topic, map[string]string{"action": action})
	apierr.WriteJSON(w, map[string]any{"ok": true, "result": result})
}
