package hubcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hubclient"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

const PoolUsage = `  personad pool list [--kind node|api|all] [--json]
                           list saved execution pools (defaults to node pools; pass --kind api or all to include API pools)
  personad pool show <id> [--json]
                           inspect one pool's ordered candidates, fallback models, and readiness
  personad pool resolve <id> [--model <m>] [--effort <e>] [--project <p>] [--machine <m>] [--json]
                           test-resolve which machine, engine, and candidate model a pool dispatches to
  personad pool save <id> --file <path|-> [--revision <n>] [--json]
                           create or update a pool from a JSON file or stdin
  personad pool delete <id> [--revision <n>]
                           delete a saved execution pool
  personad pool rollback [--revision <n>]
                           rollback execution pools to a prior revision`

const (
	poolTokenEnv     = "PERSONA_TOKEN"
	poolHubEnv       = "PERSONA_HUB"
	poolMaxRespBytes = 2 << 20
)

// Pool runs `personad pool <list|show|resolve> ...` (also reachable as `persona-hub pool ...`).
func Pool(ctx context.Context, args []string, stdout io.Writer) error {
	usage := clitext.Named("usage:\n" + PoolUsage)
	if len(args) > 0 && (clitext.IsHelpArg(args[0]) || args[0] == "help") {
		_, err := fmt.Fprintln(stdout, usage)
		return err
	}
	if len(args) == 0 {
		return clitext.UsageError(usage)
	}

	sub := args[0]
	flags := flag.NewFlagSet(sub, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	hubFlag := flags.String("hub", "", "")
	tokenFile := flags.String("token-file", "", "")
	asJSON := flags.Bool("json", false, "")

	var kindFilter, modelOverride, effortOverride, projectFlag, machineFlag, fileFlag string
	var revisionFlag int64
	hasRevision := false
	switch sub {
	case "list":
		flags.StringVar(&kindFilter, "kind", "", "")
	case "show":
		// only common flags
	case "resolve":
		flags.StringVar(&modelOverride, "model", "", "")
		flags.StringVar(&effortOverride, "effort", "", "")
		flags.StringVar(&projectFlag, "project", "", "")
		flags.StringVar(&machineFlag, "machine", "", "")
	case "save":
		flags.StringVar(&fileFlag, "file", "", "")
		flags.Int64Var(&revisionFlag, "revision", -1, "")
	case "delete", "rollback":
		flags.Int64Var(&revisionFlag, "revision", -1, "")
	default:
		return clitext.UsageError(usage)
	}

	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(stdout, usage)
		return err
	} else if err != nil {
		return clitext.UsageError(usage)
	}
	hasRevision = revisionFlag >= 0

	pos := flags.Args()
	if (sub == "list" || sub == "rollback") && len(pos) != 0 {
		return clitext.UsageError(usage)
	}
	if (sub == "show" || sub == "resolve" || sub == "save" || sub == "delete") && len(pos) != 1 {
		return clitext.UsageError(usage)
	}
	if sub == "save" && strings.TrimSpace(fileFlag) == "" {
		return clitext.UsageError("save requires --file <path|->")
	}
	if sub == "list" && kindFilter != "" && kindFilter != "all" && kindFilter != string(proto.ExecutionPoolNode) && kindFilter != string(proto.ExecutionPoolAPI) {
		return clitext.UsageError("invalid --kind: expected node, api, or all")
	}

	base, token, err := resolvePoolEndpoint(*hubFlag, *tokenFile)
	if err != nil {
		return err
	}
	client := hubclient.New(base, token, i18n.Terminal(), 20*time.Second)

	switch sub {
	case "list":
		var cat proto.ExecutionPoolCatalogView
		if _, err := client.JSON(ctx, http.MethodGet, "/api/v1/execution/pools", nil, poolMaxRespBytes, &cat); err != nil {
			return err
		}
		effectiveKind := kindFilter
		if effectiveKind == "" {
			effectiveKind = string(proto.ExecutionPoolNode)
		}
		var filtered []proto.ExecutionPoolView
		for _, p := range cat.Pools {
			kind := p.Kind
			if kind == "" {
				kind = proto.ExecutionPoolNode
			}
			if effectiveKind != "all" && string(kind) != effectiveKind {
				continue
			}
			filtered = append(filtered, p)
		}
		if *asJSON {
			return writeIndentedJSON(stdout, filtered)
		}
		return printPoolList(stdout, filtered)

	case "show":
		id := strings.TrimSpace(pos[0])
		if !hubclient.ValidID(id) {
			return clitext.UsageError("invalid pool id")
		}
		var view proto.ExecutionPoolView
		if _, err := client.JSON(ctx, http.MethodGet, "/api/v1/execution/pools/"+url.PathEscape(id), nil, poolMaxRespBytes, &view); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, view)
		}
		return printPoolDetail(stdout, view)

	case "resolve":
		id := strings.TrimSpace(pos[0])
		if !hubclient.ValidID(id) {
			return clitext.UsageError("invalid pool id")
		}
		reqBody := proto.ExecutionPoolResolveRequest{
			Pool:    id,
			Project: strings.TrimSpace(projectFlag),
			SpecOverride: proto.ExecutionSpec{
				Model:  strings.TrimSpace(modelOverride),
				Effort: strings.TrimSpace(effortOverride),
			},
		}
		if m := strings.TrimSpace(machineFlag); m != "" {
			reqBody.StickyMachine = m
			reqBody.AllowedMachines = []string{m}
		}
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		status, body, err := client.PostOperation(ctx, "/api/v1/execution/pools/resolve", "", raw, poolMaxRespBytes)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return fmt.Errorf("resolve failed (HTTP %d): %s", status, strings.TrimSpace(string(body)))
		}
		var res proto.ExecutionPoolResolveResult
		if err := json.Unmarshal(body, &res); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, res)
		}
		return printPoolResolve(stdout, res)

	case "save":
		id := strings.TrimSpace(pos[0])
		if !hubclient.ValidID(id) {
			return clitext.UsageError("invalid pool id")
		}
		var raw []byte
		if strings.TrimSpace(fileFlag) == "-" {
			raw, err = io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		} else {
			raw, err = os.ReadFile(strings.TrimSpace(fileFlag))
		}
		if err != nil {
			return err
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			return fmt.Errorf("invalid JSON payload: %w", err)
		}
		if hasRevision {
			payload["revision"] = revisionFlag
		}
		var out map[string]any
		if err := ctlJSON(ctx, base, token, http.MethodPut, "/api/v1/execution/pools/"+url.PathEscape(id), nil, payload, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out)
		}
		fmt.Fprintf(stdout, "saved pool %s (revision %v)\n", id, out["revision"])
		return nil

	case "delete":
		id := strings.TrimSpace(pos[0])
		if !hubclient.ValidID(id) {
			return clitext.UsageError("invalid pool id")
		}
		var q url.Values
		if hasRevision {
			q = url.Values{"revision": {fmt.Sprintf("%d", revisionFlag)}}
		}
		var out map[string]any
		if err := ctlJSON(ctx, base, token, http.MethodDelete, "/api/v1/execution/pools/"+url.PathEscape(id), q, nil, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out)
		}
		fmt.Fprintf(stdout, "deleted pool %s (revision %v)\n", id, out["revision"])
		return nil

	case "rollback":
		payload := map[string]any{}
		if hasRevision {
			payload["revision"] = revisionFlag
		}
		var out map[string]any
		if err := ctlJSON(ctx, base, token, http.MethodPost, "/api/v1/execution/pools/rollback", nil, payload, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out)
		}
		fmt.Fprintf(stdout, "rolled back pools (revision %v)\n", out["revision"])
		return nil
	}
	return nil
}

func resolvePoolEndpoint(hubFlag, tokenFile string) (*url.URL, string, error) {
	rawHub := strings.TrimSpace(hubFlag)
	if rawHub == "" {
		rawHub = strings.TrimSpace(os.Getenv(poolHubEnv))
	}
	var cfgListen, cfgToken string
	if rawHub == "" || (tokenFile == "" && strings.TrimSpace(os.Getenv(poolTokenEnv)) == "") {
		cfgPath := filepath.Join(identity.HomeDir(), "hub.json")
		if data, err := os.ReadFile(cfgPath); err == nil {
			var cfg struct {
				Listen string `json:"listen"`
				Token  string `json:"token"`
			}
			if json.Unmarshal(data, &cfg) == nil {
				cfgListen = strings.TrimSpace(cfg.Listen)
				cfgToken = strings.TrimSpace(cfg.Token)
			}
		}
	}
	if rawHub == "" {
		rawHub = loopbackURLFromListen(cfgListen)
	}
	base, err := hubclient.BaseURL(rawHub)
	if err != nil {
		return nil, "", clitext.UsageError("invalid --hub URL: " + err.Error())
	}
	token := ""
	if tokenFile != "" || strings.TrimSpace(os.Getenv(poolTokenEnv)) != "" {
		token, err = hubclient.Token(tokenFile, poolTokenEnv)
		if err != nil {
			return nil, "", err
		}
	} else if cfgToken != "" {
		token = cfgToken
	} else {
		return nil, "", errors.New("no hub token found (pass --token-file, set PERSONA_TOKEN, or set PERSONA_HOME)")
	}
	return base, token, nil
}

func loopbackURLFromListen(listen string) string {
	if listen == "" {
		return "http://127.0.0.1:18660"
	}
	if strings.HasPrefix(listen, ":") {
		return "http://127.0.0.1" + listen
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" {
		return "http://127.0.0.1:18660"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func writeIndentedJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func poolViewModels(p proto.ExecutionPoolConfig) []string {
	cands := p.Candidates
	if len(cands) == 0 && (p.Spec != (proto.ExecutionSpec{}) || p.Launcher != "") {
		cands = []proto.ExecutionPoolCandidate{{Spec: p.Spec, Launcher: p.Launcher}}
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range cands {
		if m := strings.TrimSpace(c.Spec.Model); m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func printPoolList(w io.Writer, pools []proto.ExecutionPoolView) error {
	if len(pools) == 0 {
		_, err := fmt.Fprintln(w, "No execution pools configured.")
		return err
	}
	for _, p := range pools {
		kind := p.Kind
		if kind == "" {
			kind = proto.ExecutionPoolNode
		}
		models := poolViewModels(p.ExecutionPoolConfig)
		modelStr := "(default)"
		if len(models) == 1 {
			modelStr = models[0]
		} else if len(models) > 1 {
			modelStr = fmt.Sprintf("%s (+%d fallback: %s)", models[0], len(models)-1, strings.Join(models[1:], ", "))
		}
		ready := "-"
		if kind == proto.ExecutionPoolNode {
			if len(p.ReadyMachines) > 0 {
				ready = strings.Join(p.ReadyMachines, ",")
			} else {
				ready = "none"
			}
		}
		slots := "unlimited"
		if p.MaxConcurrentTasks > 0 {
			slots = fmt.Sprintf("%d/%d", p.ActiveTasks, p.MaxConcurrentTasks)
		}
		namePart := ""
		if p.Name != "" && p.Name != p.ID.String() {
			namePart = fmt.Sprintf(" (%s)", p.Name)
		}
		if _, err := fmt.Fprintf(w, "%s%s\tkind=%s\tmodels=%s\tready=%s\tslots=%s\n", p.ID, namePart, kind, modelStr, ready, slots); err != nil {
			return err
		}
	}
	return nil
}

func printPoolDetail(w io.Writer, p proto.ExecutionPoolView) error {
	kind := p.Kind
	if kind == "" {
		kind = proto.ExecutionPoolNode
	}
	fmt.Fprintf(w, "pool: %s", p.ID)
	if p.Name != "" && p.Name != p.ID.String() {
		fmt.Fprintf(w, " (%s)", p.Name)
	}
	fmt.Fprintf(w, "\nkind: %s\n", kind)
	if p.Description != "" {
		fmt.Fprintf(w, "description: %s\n", p.Description)
	}
	if kind == proto.ExecutionPoolNode {
		fmt.Fprintf(w, "ready_machines: %s\n", strings.Join(p.ReadyMachines, ", "))
		if p.MaxConcurrentTasks > 0 {
			fmt.Fprintf(w, "slots: %d active / %d max (%d free)\n", p.ActiveTasks, p.MaxConcurrentTasks, p.AvailableSlots)
		} else {
			fmt.Fprintf(w, "slots: %d active / unlimited\n", p.ActiveTasks)
		}
	}
	cands := p.Candidates
	if len(cands) == 0 {
		cands = []proto.ExecutionPoolCandidate{{Spec: p.Spec, Launcher: p.Launcher, Speed: p.Speed, PermissionMode: p.PermissionMode}}
	}
	fmt.Fprintln(w, "candidates:")
	for i, c := range cands {
		role := "fallback"
		if i == 0 {
			role = "primary"
		}
		var parts []string
		if c.Spec.Runtime != "" {
			parts = append(parts, "runtime="+c.Spec.Runtime)
		}
		if c.Spec.Channel != "" {
			parts = append(parts, "channel="+c.Spec.Channel)
		}
		if c.Spec.Model != "" {
			parts = append(parts, "model="+c.Spec.Model)
		}
		if c.Spec.Effort != "" {
			parts = append(parts, "effort="+c.Spec.Effort)
		}
		if c.Launcher != "" {
			parts = append(parts, "launcher="+c.Launcher)
		}
		if c.PermissionMode != "" {
			parts = append(parts, "permission="+c.PermissionMode)
		}
		fmt.Fprintf(w, "  #%d [%s] %s\n", i+1, role, strings.Join(parts, " "))
	}
	return nil
}

func printPoolResolve(w io.Writer, res proto.ExecutionPoolResolveResult) error {
	fmt.Fprintf(w, "pool: %s (%s)\n", res.PoolID, res.Kind)
	fmt.Fprintf(w, "verdict: %s (%s)\n", res.Verdict.Level, res.Reason)
	if res.Machine != "" {
		fmt.Fprintf(w, "machine: %s\n", res.Machine)
	}
	fmt.Fprintf(w, "candidate: #%d / %d\n", res.Candidate+1, res.Of)
	fmt.Fprintf(w, "spec: runtime=%s channel=%s model=%s effort=%s\n", res.Spec.Runtime, res.Spec.Channel, res.Spec.Model, res.Spec.Effort)
	if res.Launcher != "" {
		fmt.Fprintf(w, "launcher: %s\n", res.Launcher)
	}
	return nil
}
