package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Bus token identifiers are distinct from device credentials. The creation and revocation handlers live in bus.go.
const busTokenPrefix = "jb_"

var busManagerID = lazyre.New(`^[a-z][a-z0-9-]{0,31}$`)

// ValidPeerTokenID reports whether the ID can be used for a component or carrier token.
func ValidPeerTokenID(id string) bool {
	return id != assistantwire.AssistantID && busManagerID.MatchString(id)
}

// PeerToken issues or rotates the credential for a component or carrier from the local Hub configuration.
func PeerToken(ctx context.Context, role, id, name string, out io.Writer) error {
	if !ValidPeerTokenID(id) || role != bus.RoleComponent && role != bus.RoleManager {
		return errors.New("invalid peer bus identity")
	}
	cfg, err := runningHubConfig()
	if err != nil {
		return err
	}
	if role == bus.RoleComponent && id == cfg.DevicesOwner {
		return fmt.Errorf("devices_owner %q requires a manager identity", id)
	}
	if cfg.DatabaseURL == "" {
		return errors.New("hub.json has no database_url")
	}
	database, err := db.Open(ctx, cfg.DatabaseURL, db.HubSet)
	if err != nil {
		return err
	}
	defer database.Close()
	token := busTokenPrefix + randomHex(24)
	ok, err := database.RotateBusIdentity(ctx, db.BusIdentity{
		ID: id, Role: role, Name: clip(strings.TrimSpace(name), 80),
	}, hashToken(token))
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("bus identity %q already has a different role", id)
	}
	_, err = fmt.Fprintln(out, token)
	return err
}
