// persona-cap-bridge serves workspace views as a peer component.
//
//persona:layer application
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/capbridge"
	"github.com/nwverse/persona/server/internal/component"
	"github.com/nwverse/persona/server/internal/identity"
)

func main() {
	hub := flag.String("hub", os.Getenv("PERSONA_CAP_BRIDGE_HUB"), "Hub URL")
	token := flag.String("token", "", "peer component token (defaults to PERSONA_CAP_BRIDGE_TOKEN)")
	tokenFile := flag.String("token-file", os.Getenv("PERSONA_CAP_BRIDGE_TOKEN_FILE"), "file containing the peer component token")
	apiToken := flag.String("api-token", "", "Hub REST API token (defaults to PERSONA_CAP_BRIDGE_API_TOKEN)")
	apiTokenFile := flag.String("api-token-file", os.Getenv("PERSONA_CAP_BRIDGE_API_TOKEN_FILE"), "file containing the Hub REST API token")
	id := flag.String("id", cmp.Or(os.Getenv("PERSONA_CAP_BRIDGE_ID"), "cap-workspace"), "peer component ID")
	layoutFile := flag.String("layout-file", os.Getenv("PERSONA_CAP_BRIDGE_LAYOUT_FILE"), "optional workspace layout file")
	mode := flag.String("mode", "hybrid", "workspace backend: standalone, proxy, or hybrid")
	stateFile := flag.String("state-file", cmp.Or(os.Getenv("PERSONA_CAP_BRIDGE_STATE_FILE"),
		filepath.Join(identity.HomeDir(), "cap-workspace", "state.json")), "local workspace state file")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}

	backend, err := workspaceBackend(*mode, *stateFile, *hub, credential(*apiToken, *apiTokenFile, "PERSONA_CAP_BRIDGE_API_TOKEN"))
	if err != nil {
		log.Fatal(err)
	}
	bridge, err := capbridge.New(*hub, credential(*token, *tokenFile, "PERSONA_CAP_BRIDGE_TOKEN"), *id,
		*layoutFile, backend, component.WithLogf(log.Printf))
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := bridge.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func workspaceBackend(mode, path, hub, token string) (capbridge.Backend, error) {
	switch mode {
	case "proxy":
		return capbridge.NewHTTPBackend(hub, token, nil)
	case "hybrid", "standalone":
		var sessions *capbridge.HTTPBackend
		if token != "" {
			var err error
			// Hub starts can wait for runtime startup, up to the node's startup budget.
			sessions, err = capbridge.NewHTTPBackend(hub, token, &http.Client{Timeout: 3 * time.Minute})
			if err != nil {
				return nil, err
			}
		}
		local, err := capbridge.NewLocalBackend(path, sessions)
		if err != nil {
			return nil, err
		}
		if mode == "standalone" {
			return local, nil
		}
		if sessions == nil {
			return capbridge.NewHybridBackend(nil, local), nil
		}
		upstream, err := capbridge.NewHTTPBackend(hub, token, nil)
		if err != nil {
			return nil, err
		}
		return capbridge.NewHybridBackend(upstream, local), nil
	default:
		return nil, errors.New("mode must be standalone, proxy, or hybrid")
	}
}

func credential(value, path, env string) string {
	if value != "" {
		return strings.TrimSpace(value)
	}
	if path == "" {
		return strings.TrimSpace(os.Getenv(env))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		log.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}
