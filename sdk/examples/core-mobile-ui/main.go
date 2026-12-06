// Core Mobile UI: a standalone, zero-intrusion Persona extension that renders
// Persona Core's Session Tree and Execution Pools natively on official iOS,
// Android, and macOS Persona apps via declarative UI slots.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var manifest []byte

type app struct {
	mu  sync.RWMutex
	api hubAPI
}

func main() { ext.Main(program(&app{})) }

func program(a *app) ext.Program {
	var m struct{ ID, Version string }
	_ = json.Unmarshal(manifest, &m)
	return ext.Program{
		ID:       m.ID,
		Version:  m.Version,
		Manifest: manifest,
		Init:     a.init,
		UI: map[string]ext.Page{
			"session-tree":     {Render: a.renderSessionTree, Action: a.actSessionTree},
			"execution-pools":  {Render: a.renderExecutionPools, Action: a.actExecutionPools},
			"session-overview": {Render: a.renderSessionOverview},
		},
	}
}

func (a *app) init(_ context.Context, _ *ext.Init, _ *ext.Hub) (map[string]any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.api == nil {
		env := ext.Env()
		if env.HubURL != "" {
			a.api = newHTTPHubAPI(env.HubURL, env.HubToken)
		}
	}
	return nil, nil
}

func (a *app) client() hubAPI {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.api
}
