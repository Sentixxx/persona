package forgecli

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module declares the feature. The composition root provides its connector factory.
type Module struct{}

// Info returns the embedded manifest.
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic(err)
	}
	return info
}

// Register leaves connector lifecycle to the extension manager.
func (Module) Register(modapi.Host) error { return nil }

// Provider loads connectors from the owner-supplied configuration path.
func Provider(host assistantwire.LocalConnectorHost) ([]assistantwire.LocalConnector, error) {
	path := host.ConfigPath()
	if path == "" {
		return nil, nil
	}
	if !processGroupsSupported {
		return nil, errors.New("forge CLI requires process-group support on the manager")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("forge_cli_config must name a regular JSON file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	const maxConfigBytes = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxConfigBytes {
		return nil, errors.New("provider configuration exceeds 1 MiB")
	}
	providers, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	store := host.Store()
	if len(providers) > 0 && store == nil {
		return nil, errors.New("forge CLI requires the manager's persistent settings store")
	}
	out := make([]assistantwire.LocalConnector, 0, len(providers))
	for _, cfg := range providers {
		if cfg.commentError != nil {
			host.Logf("forge CLI %s: post_comment disabled: %v", cfg.id, cfg.commentError)
		}
		out = append(out, newSource(cfg, store, host))
	}
	return out, nil
}
