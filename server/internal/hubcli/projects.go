package hubcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"

	"github.com/nwverse/persona/server/internal/clitext"
)

// Projects runs the owner Project CLI against the configured hub.
func Projects(ctx context.Context, args []string, stdout io.Writer) error {
	usage := clitext.Named("usage: personad projects sort-all [--dry-run]")
	if len(args) > 0 && (clitext.IsHelpArg(args[0]) || args[0] == "help") {
		_, err := fmt.Fprintln(stdout, usage)
		return err
	}
	if len(args) == 0 || args[0] != "sort-all" {
		return clitext.UsageError(usage)
	}
	flags := flag.NewFlagSet("sort-all", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	hub := flags.String("hub", "", "")
	tokenFile := flags.String("token-file", "", "")
	dryRun := flags.Bool("dry-run", false, "")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(stdout, usage)
		return err
	} else if err != nil || flags.NArg() != 0 {
		return clitext.UsageError(usage)
	}
	base, token, err := resolvePoolEndpoint(*hub, *tokenFile)
	if err != nil {
		return err
	}
	body := struct {
		DryRun bool `json:"dry_run"`
	}{DryRun: *dryRun}
	var result json.RawMessage
	if err := ctlJSON(ctx, base, token, http.MethodPost, "/api/v1/projects/sort-all", nil, body, &result); err != nil {
		return err
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}
