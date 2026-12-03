package extmgr

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extmgr/forgecliport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (h *Manager) registerForgeConnectors() {
	factory := forgecliport.Factory(h.modules())
	if factory == nil {
		return
	}
	connectors, err := factory(localConnectorHost{h})
	if err != nil {
		h.logf("forge CLI: %v", err)
		return
	}
	for _, c := range connectors {
		if err := h.addConnector(c); err != nil {
			h.logf("forge CLI: %v", err)
		}
	}
}

type localConnectorHost struct{ h *Manager }

func (a localConnectorHost) ConfigPath() string { return a.h.cfg.ForgeCLIConfig }

func (a localConnectorHost) ManagerID() string { return a.h.opts.ManagerID }

func (a localConnectorHost) Store() assistantwire.LocalConnectorStore {
	store, _ := a.h.store.(connectorSettingsStore)
	return store
}

func (a localConnectorHost) Language() string { return string(a.h.userLang()) }

func (a localConnectorHost) InboxBlocked(id string) bool { return a.h.inboxVisibilityBlocksSource(id) }

func (a localConnectorHost) OwnerConfirmed(ctx context.Context) bool {
	// Only callConnector attaches this per-call trace. Registry.Call enters Do
	// only on an affirmative answer; a direct Registry.Run has no trace.
	trace, _ := ctx.Value(sentTraceKey{}).(*sentTrace)
	return trace != nil && trace.card != "" && trace.answeredBy == ""
}

func (a localConnectorHost) SendToSession(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, receipt, text string) error {
	if a.h.opts.Hub == nil {
		return assistantwire.ErrSessionDeliveryNotDispatched
	}
	raw, err := json.Marshal(map[string]any{
		"session_id": session, "client_msg_id": receipt, "text": text,
		"message_source": &proto.MessageSource{Kind: proto.SourceNotice},
	})
	if err != nil {
		return err
	}
	err = a.h.opts.Hub.Call(ctx, assistantwire.MethodDevice, assistantwire.DeviceCall{
		Device: string(machine), Method: assistantwire.DeviceSessionSendOnce, Params: raw,
	}, nil)
	if errors.Is(err, bus.ErrOffline) || errors.Is(err, rpc.ErrNotSent) {
		return assistantwire.ErrSessionDeliveryNotDispatched
	}
	var refusal *rpc.Error
	if errors.As(err, &refusal) {
		switch refusal.Code {
		case assistantwire.CodeChannelSendInDoubt:
			return assistantwire.ErrSessionDeliveryUnconfirmed
		case assistantwire.CodeChannelSendRefused:
			return assistantwire.ErrSessionDeliveryRefused
		case assistantwire.CodeNoDevice, assistantwire.CodeMachineOffline:
			return assistantwire.ErrSessionDeliveryNotDispatched
		case assistantwire.CodeChannelSendReceiptConflict:
			return assistantwire.ErrSessionDeliveryReceiptConflict
		}
	}
	return err
}

func (a localConnectorHost) Logf(format string, args ...any) { a.h.logf(format, args...) }
