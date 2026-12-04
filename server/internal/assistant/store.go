package assistant

import (
	"context"
	"encoding/json"
)

// settingsPrefixStore reads every raw setting under prefix. Model migrations require the complete set, including
// records whose purpose is not in the current extension catalog.
type settingsPrefixStore interface {
	SettingsPrefix(ctx context.Context, prefix string) (map[string]json.RawMessage, error)
}
