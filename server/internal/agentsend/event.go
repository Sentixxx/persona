package agentsend

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hubclient"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// eventID is the form of an agent event id (assistant/agent_events.go newAgentEventID).
var eventID = lazyre.New(`^ev_[0-9a-f]{8,60}$`)

// agentEvent is GET /api/v1/agents/events/{id} (assistantwire.RouteAgentEvent): an event Persona spilled or queued for
// an Agent.
type agentEvent struct {
	ID          string     `json:"id"`
	Machine     string     `json:"machine_id"`
	Session     string     `json:"session_id"`
	Source      string     `json:"source"`
	CreatedAt   time.Time  `json:"created_at"`
	Queued      bool       `json:"queued"`
	DeliveredAt *time.Time `json:"delivered_at"`
	Text        string     `json:"text"`
}

// runEvent is `personad agent event <id>`: the full text of an event an Agent got as a preview, for a person
// (docs/assistant/agent-work.md, "Agent event delivery"). It prints the text, or with --json the whole record.
func runEvent(ctx context.Context, args []string, stdout io.Writer) error {
	lang := i18n.Terminal()
	usage := i18n.T(lang, "agent-send.usage", i18n.Args{"command": clitext.Named("personad agent")})
	var hub, tokenFile string
	var asJSON bool
	timeout := defaultTimeout
	flags := flag.NewFlagSet("event", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&hub, "hub", "", "")
	flags.StringVar(&tokenFile, "token-file", "", "")
	flags.DurationVar(&timeout, "timeout", defaultTimeout, "")
	flags.BoolVar(&asJSON, "json", false, "")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(stdout, usage)
		return err
	} else if err != nil || hub == "" || tokenFile == "" || flags.NArg() != 1 || timeout <= 0 || timeout > maxTimeout {
		return clitext.UsageError(usage)
	}
	id := flags.Arg(0)
	if !eventID.MatchString(id) {
		return clitext.UsageError(i18n.T(lang, "agent-send.invalid_event_id"))
	}
	base, err := hubclient.BaseURL(hub)
	if err != nil {
		return clitext.UsageError(i18n.T(lang, "agent-send.invalid_hub"))
	}
	token, err := hubclient.Token(tokenFile, "")
	if err != nil {
		return errors.New(i18n.T(lang, "agent-send.token"))
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := hubclient.New(base, token, lang, timeout)
	var ev agentEvent
	if _, err := client.JSON(requestCtx, http.MethodGet, "/api/v1/agents/events/"+url.PathEscape(id), nil, maxReplyBytes, &ev); err != nil {
		var refusal *hubclient.HTTPError
		if errors.As(err, &refusal) && refusal.Status == http.StatusNotFound {
			return errors.New(i18n.T(lang, "agent-send.event_not_found", i18n.Args{"id": id}))
		}
		if errors.As(err, &refusal) {
			return errors.New(i18n.T(lang, "agent-send.http_error", i18n.Args{"status": refusal.Status}))
		}
		return errors.New(i18n.T(lang, "agent-send.connection"))
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(ev)
	}
	_, err = fmt.Fprintln(stdout, ev.Text)
	return err
}
