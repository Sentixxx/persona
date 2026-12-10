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
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/nwverse/persona/server/internal/capbridge"
	"github.com/nwverse/persona/server/internal/component"
)

func main() {
	hub := flag.String("hub", os.Getenv("PERSONA_CAP_BRIDGE_HUB"), "Hub URL")
	token := flag.String("token", "", "peer component token (defaults to PERSONA_CAP_BRIDGE_TOKEN)")
	tokenFile := flag.String("token-file", os.Getenv("PERSONA_CAP_BRIDGE_TOKEN_FILE"), "file containing the peer component token")
	apiToken := flag.String("api-token", "", "Hub REST API token (defaults to PERSONA_CAP_BRIDGE_API_TOKEN)")
	apiTokenFile := flag.String("api-token-file", os.Getenv("PERSONA_CAP_BRIDGE_API_TOKEN_FILE"), "file containing the Hub REST API token")
	id := flag.String("id", cmp.Or(os.Getenv("PERSONA_CAP_BRIDGE_ID"), "cap-workspace"), "peer component ID")
	layoutFile := flag.String("layout-file", os.Getenv("PERSONA_CAP_BRIDGE_LAYOUT_FILE"), "optional workspace layout file")
	flag.Parse()

	backend, err := capbridge.NewHTTPBackend(*hub, credential(*apiToken, *apiTokenFile, "PERSONA_CAP_BRIDGE_API_TOKEN"), nil)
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
