package assistantwire

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// LocalConnectorStore keeps a connector's opaque state in the manager's settings
// store. UpdateSetting serializes edits across processes. Its callback does no I/O.
type LocalConnectorStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// LocalConnectorHost serves an owner-configured connector using existing manager facilities.
type LocalConnectorHost interface {
	ConfigPath() string
	ManagerID() string
	Store() LocalConnectorStore
	Language() string
	InboxBlocked(connector string) bool
	// OwnerConfirmed is evidence for execution after the owner allowed the current connector card.
	OwnerConfirmed(ctx context.Context) bool
	SendToSession(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, receipt, text string) error
	Logf(format string, args ...any)
}

// ErrSessionDeliveryUnconfirmed means the send could have reached its destination.
var ErrSessionDeliveryUnconfirmed = errors.New("session delivery is unconfirmed")

// ErrSessionDeliveryRefused means the hub checked the receipt and confirmed that it did not reach the destination.
var ErrSessionDeliveryRefused = errors.New("session delivery was refused")

// ErrSessionDeliveryNotDispatched means this attempt never reached dispatch. Earlier attempts remain unresolved.
var ErrSessionDeliveryNotDispatched = errors.New("session delivery was not dispatched")

// ErrSessionDeliveryReceiptConflict means the hub recorded the receipt for a different destination.
var ErrSessionDeliveryReceiptConflict = errors.New("session delivery receipt belongs to a different destination")

// LocalConnector is a built-in connector with its own Inbox kind descriptions.
type LocalConnector interface {
	connectorwire.Connector
	InboxKindDescriptions() map[string]string
}

// LocalConnectorFactory loads the configured connectors at manager start.
type LocalConnectorFactory func(LocalConnectorHost) ([]LocalConnector, error)
