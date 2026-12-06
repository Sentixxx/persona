//go:build !persona_without_voice && !persona_core_only

package all

import (
	"context"
	"encoding/json"
	"log"
	"net/http"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/modules/voice"
)

// The voice module: its program (`personad voice`) and what the extension host needs of its extension.
func init() {
	modules = append(modules, voice.Module{})
	builtinext.AddProgram(voice.Module{}.Info().ID, "voice", `the built-in voice extension: the hub runs it (hub.json extensions, docs/extensions/extensions.md "Built-in voice extension")`,
		func(ctx context.Context, _ string) error { return voice.Run(ctx) })
	builtinext.ProvideVoice(voice.Module{}.Info().ID, builtinext.Voice{
		TranscriptionContribution: voice.TranscriptionContribution,
		GatewayProvider:           voice.GatewayProviderJSON,
		State: func(s builtinext.VoiceSources) (string, []string, error) {
			return voice.MergeState(s.Form, s.Key, s.TTSKey, s.HubJSON, s.Gateway)
		},
		FormURL:    voice.FormURL,
		FormTTSURL: voice.FormTTSURL,
		Handler: func(config json.RawMessage, hubURL, hubToken string, logger *log.Logger) (http.Handler, error) {
			return voice.NewHandler(config, hubURL, hubToken, logger)
		},
	})
}
