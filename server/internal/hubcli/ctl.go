package hubcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hubclient"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ControlPlaneUsage lists the CLI commands aligned with the Persona Core control plane.
const ControlPlaneUsage = PoolUsage + `
  personad provider list|show|save|delete|rollback|validate …
                           manage API gateways, native logins, and validate execution combinations
  personad machine list|rename|topology …
                           list machines, rename a computer, and inspect or update topology zones
  personad binding list|set …
                           inspect and set default pool bindings (chat, agent, triage, supervise)
  personad tree list|show|root|spawn|state|config|reparent|cancel …
                           manage unified Project / Session Tree nodes and sub-issues
  personad projects sort-all [--dry-run]
                           preview or apply Project sorting rules
  personad todo list|show|add|done|reopen …
                           manage todos and supervision items`

// ctlJSON performs an authenticated JSON HTTP call against the hub for any verb (GET/POST/PUT/PATCH/DELETE).
func ctlJSON(ctx context.Context, base *url.URL, token, method, path string, query url.Values, body any, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	u := *base
	u.RawPath = strings.TrimRight(u.EscapedPath(), "/") + path
	u.Path, _ = url.PathUnescape(u.RawPath)
	if query != nil {
		u.RawQuery = query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", string(i18n.Terminal()))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 25 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, poolMaxRespBytes+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > poolMaxRespBytes {
		return errors.New("hub response exceeded size limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if json.Unmarshal(data, &apiErr) == nil && apiErr.Error != "" {
			return fmt.Errorf("HTTP %d (%s): %s", resp.StatusCode, apiErr.Code, apiErr.Error)
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// ── provider ───────────────────────────────────────────────────────────────

const providerUsage = `usage:
  personad provider list [--json]
  personad provider show <name> [--json]
  personad provider save <name> --file <path|-> [--revision <n>] [--json]
  personad provider delete <name> [--revision <n>]
  personad provider rollback [--revision <n>]
  personad provider validate --machine <m> [--runtime <r>] [--channel <c>] [--model <m>] [--effort <e>] [--json]`

// Provider runs `personad provider <list|show|save|delete|rollback|validate> ...`.
func Provider(ctx context.Context, args []string, stdout io.Writer) error {
	usage := clitext.Named(providerUsage)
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

	var rev int64 = -1
	var fileFlag, machine, runtime, channel, model, effort string
	switch sub {
	case "list", "show":
	case "save":
		flags.StringVar(&fileFlag, "file", "", "")
		flags.Int64Var(&rev, "revision", -1, "")
	case "delete", "rollback":
		flags.Int64Var(&rev, "revision", -1, "")
	case "validate":
		flags.StringVar(&machine, "machine", "", "")
		flags.StringVar(&runtime, "runtime", "", "")
		flags.StringVar(&channel, "channel", "", "")
		flags.StringVar(&model, "model", "", "")
		flags.StringVar(&effort, "effort", "", "")
	default:
		return clitext.UsageError(usage)
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(stdout, usage)
		return err
	} else if err != nil {
		return clitext.UsageError(usage)
	}
	pos := flags.Args()
	if (sub == "list" || sub == "validate" || sub == "rollback") && len(pos) != 0 {
		return clitext.UsageError(usage)
	}
	if (sub == "show" || sub == "save" || sub == "delete") && len(pos) != 1 {
		return clitext.UsageError(usage)
	}
	if sub == "save" && strings.TrimSpace(fileFlag) == "" {
		return clitext.UsageError("save requires --file <path|->")
	}
	if sub == "validate" && strings.TrimSpace(machine) == "" {
		return clitext.UsageError("validate requires --machine <id>")
	}

	base, token, err := resolvePoolEndpoint(*hubFlag, *tokenFile)
	if err != nil {
		return err
	}

	switch sub {
	case "list":
		var channels struct {
			Revision int64 `json:"revision"`
			Channels []struct {
				Name        string `json:"name"`
				DisplayName string `json:"display_name"`
				BaseURL     string `json:"base_url"`
				HasKey      bool   `json:"has_key"`
				Share       string `json:"share"`
				Models      []struct {
					Canonical string `json:"canonical"`
				} `json:"models"`
			} `json:"channels"`
		}
		if err := ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/execution/channels", nil, nil, &channels); err != nil {
			return err
		}
		var catalog struct {
			Machines []proto.MachineReadiness `json:"machines"`
		}
		_ = ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/execution/catalog", nil, nil, &catalog)
		if *asJSON {
			return writeIndentedJSON(stdout, map[string]any{"channels": channels.Channels, "machines": catalog.Machines})
		}
		fmt.Fprintln(stdout, "API Gateways:")
		if len(channels.Channels) == 0 {
			fmt.Fprintln(stdout, "  (none)")
		}
		for _, ch := range channels.Channels {
			title := ch.Name
			if ch.DisplayName != "" && ch.DisplayName != ch.Name {
				title = fmt.Sprintf("%s (%s)", ch.Name, ch.DisplayName)
			}
			keyState := "no-key"
			if ch.HasKey {
				keyState = "key-ok"
			}
			fmt.Fprintf(stdout, "  %s\turl=%s\t%s\tmodels=%d\tscope=%s\n", title, ch.BaseURL, keyState, len(ch.Models), ch.Share)
		}
		fmt.Fprintln(stdout, "Native Machine Logins:")
		if len(catalog.Machines) == 0 {
			fmt.Fprintln(stdout, "  (none)")
		}
		for _, m := range catalog.Machines {
			chSet := map[string]bool{}
			var shells []string
			for _, c := range m.Channels {
				chSet[c] = true
				if strings.HasPrefix(c, "shell:") {
					shells = append(shells, c)
				}
			}
			var parts []string
			for _, rt := range m.Runtimes {
				if chSet["native:"+rt] {
					parts = append(parts, rt+"(native)")
				} else {
					parts = append(parts, rt)
				}
			}
			parts = append(parts, shells...)
			status := "offline"
			if m.Online {
				status = "online"
			}
			rtSummary := "(none)"
			if len(parts) > 0 {
				rtSummary = strings.Join(parts, ", ")
			}
			fmt.Fprintf(stdout, "  %s\t%s\t%s\n", m.Machine, status, rtSummary)
		}
		return nil

	case "show":
		name := strings.TrimSpace(pos[0])
		var channels struct {
			Channels []map[string]any `json:"channels"`
		}
		if err := ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/execution/channels", nil, nil, &channels); err != nil {
			return err
		}
		for _, ch := range channels.Channels {
			if fmt.Sprint(ch["name"]) == name {
				return writeIndentedJSON(stdout, ch)
			}
		}
		return fmt.Errorf("provider %q not found", name)

	case "save":
		name := strings.TrimSpace(pos[0])
		if !hubclient.ValidID(name) {
			return clitext.UsageError("invalid provider name")
		}
		payload, err := readJSONPayload(fileFlag)
		if err != nil {
			return err
		}
		if rev >= 0 {
			payload["revision"] = rev
		}
		var out map[string]any
		if err := ctlJSON(ctx, base, token, http.MethodPut, "/api/v1/execution/channels/"+url.PathEscape(name), nil, payload, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out)
		}
		fmt.Fprintf(stdout, "saved provider %s (revision %v)\n", name, out["revision"])
		return nil

	case "delete":
		name := strings.TrimSpace(pos[0])
		if !hubclient.ValidID(name) {
			return clitext.UsageError("invalid provider name")
		}
		var q url.Values
		if rev >= 0 {
			q = url.Values{"revision": {strconv.FormatInt(rev, 10)}}
		}
		var out map[string]any
		if err := ctlJSON(ctx, base, token, http.MethodDelete, "/api/v1/execution/channels/"+url.PathEscape(name), q, nil, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out)
		}
		fmt.Fprintf(stdout, "deleted provider %s\n", name)
		return nil

	case "rollback":
		payload := map[string]any{}
		if rev >= 0 {
			payload["revision"] = rev
		}
		var out map[string]any
		if err := ctlJSON(ctx, base, token, http.MethodPost, "/api/v1/execution/channels/rollback", nil, payload, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out)
		}
		fmt.Fprintf(stdout, "rolled back providers (revision %v)\n", out["revision"])
		return nil

	case "validate":
		req := proto.ExecutionValidateRequest{
			Machine: strings.TrimSpace(machine),
			Spec: proto.ExecutionSpec{
				Runtime: strings.TrimSpace(runtime),
				Channel: strings.TrimSpace(channel),
				Model:   strings.TrimSpace(model),
				Effort:  strings.TrimSpace(effort),
			},
		}
		var out proto.CombinationVerdict
		if err := ctlJSON(ctx, base, token, http.MethodPost, "/api/v1/execution/validate", nil, req, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out)
		}
		fmt.Fprintf(stdout, "level: %s\n", out.Level)
		fmt.Fprintf(stdout, "spec: runtime=%s channel=%s model=%s effort=%s\n", out.Spec.Runtime, out.Spec.Channel, out.Spec.Model, out.Spec.Effort)
		for _, r := range out.Reasons {
			fmt.Fprintf(stdout, "reason [%s/%s]: %s\n", r.Dimension, r.Code, r.Text)
		}
		return nil
	}
	return nil
}

func readJSONPayload(fileFlag string) (map[string]any, error) {
	var raw []byte
	var err error
	if strings.TrimSpace(fileFlag) == "-" {
		raw, err = io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	} else {
		raw, err = os.ReadFile(strings.TrimSpace(fileFlag))
	}
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("invalid JSON payload: %w", err)
	}
	return payload, nil
}

// ── machine ────────────────────────────────────────────────────────────────

const machineUsage = `usage:
  personad machine list [--json]
  personad machine rename <id> <new-name>
  personad machine topology [--file <path|->] [--revision <n>] [--json]`

// Machine runs `personad machine <list|rename|topology> ...`.
func Machine(ctx context.Context, args []string, stdout io.Writer) error {
	usage := clitext.Named(machineUsage)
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
	var fileFlag string
	var rev int64 = -1
	if sub == "topology" {
		flags.StringVar(&fileFlag, "file", "", "")
		flags.Int64Var(&rev, "revision", -1, "")
	}

	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(stdout, usage)
		return err
	} else if err != nil {
		return clitext.UsageError(usage)
	}
	pos := flags.Args()
	switch sub {
	case "list", "topology":
		if len(pos) != 0 {
			return clitext.UsageError(usage)
		}
	case "rename":
		if len(pos) != 2 {
			return clitext.UsageError(usage)
		}
	default:
		return clitext.UsageError(usage)
	}

	base, token, err := resolvePoolEndpoint(*hubFlag, *tokenFile)
	if err != nil {
		return err
	}

	switch sub {
	case "list":
		var resp struct {
			Machines []struct {
				ID      string `json:"id"`
				Name    string `json:"name"`
				Online  bool   `json:"online"`
				OS      string `json:"os"`
				Version string `json:"version"`
			} `json:"machines"`
		}
		if err := ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/machines", nil, nil, &resp); err != nil {
			return err
		}
		var topo proto.ExecutionTopologyView
		_ = ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/execution/topology", nil, nil, &topo)
		if *asJSON {
			return writeIndentedJSON(stdout, resp.Machines)
		}
		zoneByMachine := map[string][]string{}
		for _, z := range topo.Zones {
			for _, mid := range z.Machines {
				zoneByMachine[mid] = append(zoneByMachine[mid], z.Name)
			}
		}
		for _, m := range resp.Machines {
			state := "offline"
			if m.Online {
				state = "online"
			}
			zones := "-"
			if len(zoneByMachine[m.ID]) > 0 {
				zones = strings.Join(zoneByMachine[m.ID], ",")
			}
			name := m.Name
			if name == "" {
				name = m.ID
			}
			fmt.Fprintf(stdout, "%s\tname=%s\t%s\tzones=%s\tos=%s\n", m.ID, name, state, zones, m.OS)
		}
		return nil

	case "rename":
		id := strings.TrimSpace(pos[0])
		newName := strings.TrimSpace(pos[1])
		if !hubclient.ValidID(id) {
			return clitext.UsageError("invalid machine id")
		}
		var out struct {
			Name string `json:"name"`
		}
		if err := ctlJSON(ctx, base, token, http.MethodPut, "/api/v1/machines/"+url.PathEscape(id)+"/name", nil, map[string]string{"name": newName}, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out)
		}
		fmt.Fprintf(stdout, "renamed machine %s -> %s\n", id, out.Name)
		return nil

	case "topology":
		if strings.TrimSpace(fileFlag) != "" {
			payload, err := readJSONPayload(fileFlag)
			if err != nil {
				return err
			}
			if rev >= 0 {
				payload["revision"] = rev
			}
			var out map[string]any
			if err := ctlJSON(ctx, base, token, http.MethodPut, "/api/v1/execution/topology", nil, payload, &out); err != nil {
				return err
			}
			if *asJSON {
				return writeIndentedJSON(stdout, out)
			}
			fmt.Fprintf(stdout, "saved topology (revision %v)\n", out["revision"])
			return nil
		}
		var topo proto.ExecutionTopologyView
		if err := ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/execution/topology", nil, nil, &topo); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, topo)
		}
		fmt.Fprintf(stdout, "revision: %d\n", topo.Revision)
		fmt.Fprintln(stdout, "zones:")
		if len(topo.Zones) == 0 {
			fmt.Fprintln(stdout, "  (none)")
		}
		for _, z := range topo.Zones {
			fmt.Fprintf(stdout, "  %s (%s)\tmachines=%s\n", z.ID, z.Name, strings.Join(z.Machines, ","))
		}
		if len(topo.ProjectRoutes) > 0 {
			fmt.Fprintln(stdout, "project_routes:")
			for _, pr := range topo.ProjectRoutes {
				fmt.Fprintf(stdout, "  %s (%s)\tzone=%s\tdefault_pool=%s\tmachines=%s\n", pr.ID, pr.Name, pr.Zone, pr.DefaultPool, strings.Join(pr.Machines, ","))
			}
		}
		return nil
	}
	return nil
}

// ── binding ────────────────────────────────────────────────────────────────

const bindingUsage = `usage:
  personad binding list [--json]
  personad binding set <chat|agent|triage|supervise|purpose-id> <pool-id|default>`

type bindingSlotDef struct {
	Key          string
	Label        string
	PurposeIDs   []string
	RequiredKind proto.ExecutionPoolKind
	SyncAll      bool
}

var cliBindingSlots = []bindingSlotDef{
	{Key: "chat", Label: "Main chat", PurposeIDs: []string{"assistant.main", "assistant"}, RequiredKind: proto.ExecutionPoolNode},
	{Key: "agent", Label: "Default agent", PurposeIDs: []string{"agent.new"}, RequiredKind: proto.ExecutionPoolNode},
	{Key: "triage", Label: "Triage & light tasks", PurposeIDs: []string{"inbox.triage", "agent.delegate"}, RequiredKind: proto.ExecutionPoolAPI, SyncAll: true},
	{Key: "supervise", Label: "Supervision", PurposeIDs: []string{"assistant.supervise"}, RequiredKind: proto.ExecutionPoolNode},
}

type modelConfigResp struct {
	Purposes []struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Kind        string   `json:"kind"`
		Revision    int64    `json:"revision"`
		Fields      []string `json:"fields"`
		ProviderIDs []string `json:"provider_ids"`
		Override    struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
			Effort   string `json:"effort"`
		} `json:"override"`
		Effective struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
			Effort   string `json:"effort"`
		} `json:"effective"`
	} `json:"purposes"`
	Providers []struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Kind  string `json:"kind"`
		Agent string `json:"agent"`
		API   string `json:"api"`
	} `json:"providers"`
}

// Binding runs `personad binding <list|set> ...`.
func Binding(ctx context.Context, args []string, stdout io.Writer) error {
	usage := clitext.Named(bindingUsage)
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

	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(stdout, usage)
		return err
	} else if err != nil {
		return clitext.UsageError(usage)
	}
	pos := flags.Args()
	switch sub {
	case "list":
		if len(pos) != 0 {
			return clitext.UsageError(usage)
		}
	case "set":
		if len(pos) != 2 {
			return clitext.UsageError(usage)
		}
	default:
		return clitext.UsageError(usage)
	}

	base, token, err := resolvePoolEndpoint(*hubFlag, *tokenFile)
	if err != nil {
		return err
	}

	var mc modelConfigResp
	if err := ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/model-config", nil, nil, &mc); err != nil {
		return err
	}
	var poolCat proto.ExecutionPoolCatalogView
	_ = ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/execution/pools", nil, nil, &poolCat)

	switch sub {
	case "list":
		if *asJSON {
			return writeIndentedJSON(stdout, mc.Purposes)
		}
		for _, slot := range cliBindingSlots {
			eff := "(unset)"
			for _, pid := range slot.PurposeIDs {
				for _, p := range mc.Purposes {
					if p.ID != pid {
						continue
					}
					prov := p.Effective.Provider
					if strings.HasPrefix(prov, "legacy.") {
						prov = "(default)"
					} else {
						prov = strings.TrimPrefix(prov, "launcher.")
					}
					if p.Effective.Model != "" {
						eff = prov + " · " + p.Effective.Model
					} else if prov != "" {
						eff = prov
					}
					break
				}
				if eff != "(unset)" {
					break
				}
			}
			fmt.Fprintf(stdout, "%-10s\trequired=%-4s\teffective=%s\n", slot.Key, slot.RequiredKind, eff)
		}
		return nil

	case "set":
		slotOrPurpose := strings.TrimSpace(pos[0])
		poolTarget := strings.TrimSpace(pos[1])

		var targetIDs []string
		requiredKind := proto.ExecutionPoolNode
		matchedSlot := false
		for _, s := range cliBindingSlots {
			if s.Key == slotOrPurpose {
				matchedSlot = true
				requiredKind = s.RequiredKind
				for _, pid := range s.PurposeIDs {
					for _, p := range mc.Purposes {
						if p.ID == pid {
							targetIDs = append(targetIDs, pid)
							break
						}
					}
					if !s.SyncAll && len(targetIDs) > 0 {
						break
					}
				}
				break
			}
		}
		if !matchedSlot {
			for _, p := range mc.Purposes {
				if p.ID == slotOrPurpose {
					targetIDs = []string{p.ID}
					if p.Kind == "api" {
						requiredKind = proto.ExecutionPoolAPI
					}
					break
				}
			}
		}
		if len(targetIDs) == 0 {
			return fmt.Errorf("unknown binding slot or purpose %q", slotOrPurpose)
		}

		var chosenPool *proto.ExecutionPoolView
		if poolTarget != "default" && poolTarget != "none" && poolTarget != "" {
			for i := range poolCat.Pools {
				if poolCat.Pools[i].ID.String() == poolTarget {
					chosenPool = &poolCat.Pools[i]
					break
				}
			}
			if chosenPool == nil {
				return fmt.Errorf("pool %q not found", poolTarget)
			}
			pk := chosenPool.Kind
			if pk == "" {
				pk = proto.ExecutionPoolNode
			}
			if pk != requiredKind {
				return fmt.Errorf("binding %q requires a %s pool, but %q is a %s pool", slotOrPurpose, requiredKind, poolTarget, pk)
			}
		}

		for _, pid := range targetIDs {
			for _, p := range mc.Purposes {
				if p.ID != pid {
					continue
				}
				patch := map[string]any{"revision": p.Revision}
				if chosenPool == nil {
					patch["provider"] = nil
					patch["model"] = nil
					if containsStr(p.Fields, "effort") {
						patch["effort"] = nil
					}
				} else {
					provID, model, effort, err := resolvePoolToModelConfig(chosenPool, p.Kind, p.ProviderIDs, mc.Providers)
					if err != nil {
						return err
					}
					patch["provider"] = provID
					if model != "" {
						patch["model"] = model
					} else {
						patch["model"] = nil
					}
					if containsStr(p.Fields, "effort") {
						if effort != "" {
							patch["effort"] = effort
						} else {
							patch["effort"] = nil
						}
					}
				}
				if err := ctlJSON(ctx, base, token, http.MethodPatch, "/api/v1/model-config/purposes/"+url.PathEscape(pid), nil, patch, nil); err != nil {
					return err
				}
			}
		}
		fmt.Fprintf(stdout, "updated binding %s -> %s\n", slotOrPurpose, poolTarget)
		return nil
	}
	return nil
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func resolvePoolToModelConfig(
	pool *proto.ExecutionPoolView,
	purposeKind string,
	allowedProviderIDs []string,
	providers []struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Kind  string `json:"kind"`
		Agent string `json:"agent"`
		API   string `json:"api"`
	},
) (string, string, string, error) {
	cands := pool.Candidates
	if len(cands) == 0 {
		cands = []proto.ExecutionPoolCandidate{{Spec: pool.Spec, Launcher: pool.Launcher}}
	}
	if len(cands) == 0 {
		return "", "", "", fmt.Errorf("pool %q has no candidates", pool.ID)
	}
	first := cands[0]
	ch := strings.TrimSpace(first.Spec.Channel)
	rt := strings.TrimSpace(first.Spec.Runtime)
	if rt == "" && strings.HasPrefix(ch, "native:") {
		rt = strings.TrimPrefix(ch, "native:")
	}

	eligible := func(id, kind string) bool {
		if len(allowedProviderIDs) > 0 && !containsStr(allowedProviderIDs, id) {
			return false
		}
		if purposeKind == "api" || pool.Kind == proto.ExecutionPoolAPI {
			return kind == "api"
		}
		return true
	}

	if purposeKind == "api" || pool.Kind == proto.ExecutionPoolAPI {
		if ch != "" {
			for _, suffix := range []string{"-api-messages", "-api-responses", "-api-chat"} {
				want := "launcher." + ch + suffix
				for _, pr := range providers {
					if pr.ID == want && eligible(pr.ID, pr.Kind) {
						return pr.ID, first.Spec.Model, first.Spec.Effort, nil
					}
				}
			}
			for _, pr := range providers {
				if eligible(pr.ID, pr.Kind) && (pr.ID == ch || strings.HasSuffix(pr.ID, "."+ch) || strings.Contains(pr.ID, ch)) {
					return pr.ID, first.Spec.Model, first.Spec.Effort, nil
				}
			}
		}
		return "", "", "", fmt.Errorf("no compatible direct-API provider found for pool %q", pool.ID)
	}

	if first.Launcher != "" {
		for _, pr := range providers {
			if (pr.ID == "launcher."+first.Launcher || pr.ID == first.Launcher) && eligible(pr.ID, pr.Kind) {
				return pr.ID, first.Spec.Model, first.Spec.Effort, nil
			}
		}
	}
	if strings.HasPrefix(ch, "native:") || (ch == "" && rt != "") {
		want := "launcher." + rt
		if rt == "" {
			want = "launcher.claude"
		}
		for _, pr := range providers {
			if (pr.ID == want || pr.Agent == rt) && eligible(pr.ID, pr.Kind) {
				return pr.ID, first.Spec.Model, first.Spec.Effort, nil
			}
		}
	}
	if ch != "" {
		for _, pr := range providers {
			if eligible(pr.ID, pr.Kind) && (pr.ID == "launcher."+ch+"-"+rt || pr.ID == "launcher."+ch+"-api-messages" || strings.Contains(pr.ID, ch)) {
				return pr.ID, first.Spec.Model, first.Spec.Effort, nil
			}
		}
	}
	return "", "", "", fmt.Errorf("no compatible provider found for pool %q", pool.ID)
}

// ── tree (Unified Session === Project Tree) ───────────────────────────────

const treeUsage = `usage:
  personad tree list [--todo <id>] [--projects] [--limit <n>] [--json]
  personad tree show <machine>/<session> [--json]
  personad tree root --machine <m> --session <s> --title <t> [--pool <p>] [--repo <r>] [--zone <z>] [--dir <m:path>] [--todo <id>] [--create-todo] [--json]
  personad tree spawn --parent <m/s> --title <t> [--machine <m>] [--pool <p>] [--prompt <text>] [--todo <id>] [--create-todo] [--json]
  personad tree state <m/s> <active|waiting|in_review|needs_you|completed|failed|canceled> [--summary <text>]
  personad tree config <m/s> [--title <t>] [--pool <p>] [--repo <r>] [--zone <z>] [--todo <id>] [--instructions <text>]
  personad tree reparent <m/s> [--parent <m/s|root>]
  personad tree cancel <m/s> [--reason <text>]`

func splitSessionRef(raw string) (string, string, error) {
	raw = strings.TrimPrefix(strings.TrimSpace(raw), "session:")
	m, s, ok := strings.Cut(raw, "/")
	if !ok || strings.TrimSpace(m) == "" || strings.TrimSpace(s) == "" {
		return "", "", clitext.UsageError("session reference must be <machine>/<session>")
	}
	return strings.TrimSpace(m), strings.TrimSpace(s), nil
}

// Tree runs `personad tree <list|show|root|spawn|state|config|reparent|cancel> ...`.
func Tree(ctx context.Context, args []string, stdout io.Writer) error {
	usage := clitext.Named(treeUsage)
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

	var todoID, machine, session, parentRef, title, pool, repo, zone, dirFlag, prompt, summary, instructions, reason string
	var projectsOnly, createTodo bool
	var limit int
	switch sub {
	case "list":
		flags.StringVar(&todoID, "todo", "", "")
		flags.BoolVar(&projectsOnly, "projects", false, "")
		flags.IntVar(&limit, "limit", 50, "")
	case "show":
	case "root":
		flags.StringVar(&machine, "machine", "", "")
		flags.StringVar(&session, "session", "", "")
		flags.StringVar(&title, "title", "", "")
		flags.StringVar(&pool, "pool", "", "")
		flags.StringVar(&repo, "repo", "", "")
		flags.StringVar(&zone, "zone", "", "")
		flags.StringVar(&dirFlag, "dir", "", "")
		flags.StringVar(&todoID, "todo", "", "")
		flags.BoolVar(&createTodo, "create-todo", false, "")
	case "spawn":
		flags.StringVar(&parentRef, "parent", "", "")
		flags.StringVar(&machine, "machine", "", "")
		flags.StringVar(&title, "title", "", "")
		flags.StringVar(&pool, "pool", "", "")
		flags.StringVar(&prompt, "prompt", "", "")
		flags.StringVar(&todoID, "todo", "", "")
		flags.BoolVar(&createTodo, "create-todo", false, "")
	case "state":
		flags.StringVar(&summary, "summary", "", "")
	case "config":
		flags.StringVar(&title, "title", "", "")
		flags.StringVar(&pool, "pool", "", "")
		flags.StringVar(&repo, "repo", "", "")
		flags.StringVar(&zone, "zone", "", "")
		flags.StringVar(&todoID, "todo", "", "")
		flags.StringVar(&instructions, "instructions", "", "")
	case "reparent":
		flags.StringVar(&parentRef, "parent", "root", "")
	case "cancel":
		flags.StringVar(&reason, "reason", "", "")
	default:
		return clitext.UsageError(usage)
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(stdout, usage)
		return err
	} else if err != nil {
		return clitext.UsageError(usage)
	}
	pos := flags.Args()
	base, token, err := resolvePoolEndpoint(*hubFlag, *tokenFile)
	if err != nil {
		return err
	}

	switch sub {
	case "list":
		q := url.Values{}
		if todoID != "" {
			q.Set("todo_id", todoID)
			var out struct {
				Nodes []proto.SessionTreeNode `json:"nodes"`
			}
			if err := ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/sessions/tree", q, nil, &out); err != nil {
				return err
			}
			if *asJSON {
				return writeIndentedJSON(stdout, out.Nodes)
			}
			for _, n := range out.Nodes {
				fmt.Fprintf(stdout, "%s/%s\t[%s]\t%s\tpool=%s\ttodo=%s\n", n.MachineID, n.SessionID, n.State, n.Title, n.DefaultPool, n.TodoID)
			}
			return nil
		}
		if projectsOnly {
			q.Set("has_directories", "1")
		}
		if limit > 0 {
			q.Set("limit", strconv.Itoa(limit))
		}
		var out struct {
			Trees []proto.SessionTreeView `json:"trees"`
		}
		if err := ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/sessions/tree", q, nil, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out.Trees)
		}
		if len(out.Trees) == 0 {
			fmt.Fprintln(stdout, "No session trees found.")
			return nil
		}
		for _, tr := range out.Trees {
			printTreeView(stdout, tr, 0)
		}
		return nil

	case "show":
		if len(pos) != 1 {
			return clitext.UsageError(usage)
		}
		mid, sid, err := splitSessionRef(pos[0])
		if err != nil {
			return err
		}
		var view proto.SessionTreeView
		if err := ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/sessions/tree", url.Values{"machine_id": {mid}, "session_id": {sid}}, nil, &view); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, view)
		}
		printTreeView(stdout, view, 0)
		return nil

	case "root":
		if machine == "" || session == "" {
			return clitext.UsageError("root requires --machine and --session")
		}
		req := proto.SessionTreeRootRequest{
			MachineID:   machine,
			SessionID:   session,
			Title:       title,
			DefaultPool: pool,
			Repo:        repo,
			Zone:        zone,
			TodoID:      todoID,
			CreateTodo:  createTodo,
		}
		if dirFlag != "" {
			dm, dp, ok := strings.Cut(dirFlag, ":")
			if ok && dm != "" && dp != "" {
				req.Directories = []proto.SessionDirectory{{MachineID: dm, Path: dp, Role: proto.SessionDirPrimary}}
			}
		}
		var out map[string]any
		if err := ctlJSON(ctx, base, token, http.MethodPost, "/api/v1/sessions/tree/roots", nil, req, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out)
		}
		fmt.Fprintf(stdout, "saved root %s/%s\n", machine, session)
		return nil

	case "spawn":
		pm, ps, err := splitSessionRef(parentRef)
		if err != nil {
			return clitext.UsageError("spawn requires --parent <machine>/<session>")
		}
		req := proto.SessionTreeSpawnRequest{
			ParentMachineID: pm,
			ParentSessionID: ps,
			MachineID:       machine,
			Title:           title,
			DefaultPool:     pool,
			Prompt:          prompt,
			TodoID:          todoID,
			CreateTodo:      createTodo,
		}
		var out struct {
			Node proto.SessionTreeNode `json:"node"`
		}
		if err := ctlJSON(ctx, base, token, http.MethodPost, "/api/v1/sessions/tree/spawn", nil, req, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out.Node)
		}
		fmt.Fprintf(stdout, "spawned %s/%s [%s] %s\n", out.Node.MachineID, out.Node.SessionID, out.Node.State, out.Node.Title)
		return nil

	case "state":
		if len(pos) != 2 {
			return clitext.UsageError(usage)
		}
		mid, sid, err := splitSessionRef(pos[0])
		if err != nil {
			return err
		}
		st := proto.SessionTreeState(strings.TrimSpace(pos[1]))
		if !st.Valid() {
			return clitext.UsageError("invalid state: " + pos[1])
		}
		req := proto.SessionTreeStateRequest{MachineID: mid, SessionID: sid, State: st}
		if summary != "" {
			req.ArtifactSummary = &summary
		}
		var out map[string]any
		if err := ctlJSON(ctx, base, token, http.MethodPost, "/api/v1/sessions/tree/state", nil, req, &out); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "updated %s/%s -> %s\n", mid, sid, st)
		return nil

	case "config":
		if len(pos) != 1 {
			return clitext.UsageError(usage)
		}
		mid, sid, err := splitSessionRef(pos[0])
		if err != nil {
			return err
		}
		req := proto.SessionTreeConfigRequest{MachineID: mid, SessionID: sid}
		flags.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "title":
				v := title
				req.Title = &v
			case "pool":
				v := pool
				req.DefaultPool = &v
			case "repo":
				v := repo
				req.Repo = &v
			case "zone":
				v := zone
				req.Zone = &v
			case "todo":
				v := todoID
				req.TodoID = &v
			case "instructions":
				v := instructions
				req.Instructions = &v
			}
		})
		var out map[string]any
		if err := ctlJSON(ctx, base, token, http.MethodPut, "/api/v1/sessions/tree/config", nil, req, &out); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "updated config for %s/%s\n", mid, sid)
		return nil

	case "reparent":
		if len(pos) != 1 {
			return clitext.UsageError(usage)
		}
		mid, sid, err := splitSessionRef(pos[0])
		if err != nil {
			return err
		}
		req := proto.SessionTreeReparentRequest{MachineID: mid, SessionID: sid}
		if parentRef != "" && parentRef != "root" {
			pm, ps, err := splitSessionRef(parentRef)
			if err != nil {
				return err
			}
			req.NewParentMachineID, req.NewParentSessionID = pm, ps
		}
		if err := ctlJSON(ctx, base, token, http.MethodPost, "/api/v1/sessions/tree/reparent", nil, req, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "reparented %s/%s -> %s\n", mid, sid, parentRef)
		return nil

	case "cancel":
		if len(pos) != 1 {
			return clitext.UsageError(usage)
		}
		mid, sid, err := splitSessionRef(pos[0])
		if err != nil {
			return err
		}
		var res proto.SessionTreeCancelResult
		if err := ctlJSON(ctx, base, token, http.MethodPost, "/api/v1/sessions/tree/cancel", nil, proto.SessionTreeCancelRequest{MachineID: mid, SessionID: sid, Reason: reason}, &res); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, res)
		}
		fmt.Fprintf(stdout, "canceled %d node(s)\n", len(res.Canceled))
		return nil
	}
	return nil
}

func printTreeView(w io.Writer, tv proto.SessionTreeView, depth int) {
	indent := strings.Repeat("  ", depth)
	n := tv.Node
	var meta []string
	if n.DefaultPool != "" {
		meta = append(meta, "pool="+n.DefaultPool)
	}
	if n.TodoID != "" {
		meta = append(meta, "todo="+n.TodoID)
	}
	if len(n.Directories) > 0 {
		meta = append(meta, fmt.Sprintf("dirs=%d", len(n.Directories)))
	}
	extra := ""
	if len(meta) > 0 {
		extra = "  (" + strings.Join(meta, ", ") + ")"
	}
	fmt.Fprintf(w, "%s- %s/%s [%s] %s%s\n", indent, n.MachineID, n.SessionID, n.State, n.Title, extra)
	for _, ch := range tv.Children {
		printTreeView(w, ch, depth+1)
	}
}

// ── todo ───────────────────────────────────────────────────────────────────

const todoUsage = `usage:
  personad todo list [--state open|done|all] [--json]
  personad todo show <id> [--json]
  personad todo add <title> [--note <text>] [--json]
  personad todo done <id>
  personad todo reopen <id>`

// Todo runs `personad todo <list|show|add|done|reopen> ...`.
func Todo(ctx context.Context, args []string, stdout io.Writer) error {
	usage := clitext.Named(todoUsage)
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
	var stateFilter, note string
	switch sub {
	case "list":
		flags.StringVar(&stateFilter, "state", "open", "")
	case "add":
		flags.StringVar(&note, "note", "", "")
	case "show", "done", "reopen":
	default:
		return clitext.UsageError(usage)
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(stdout, usage)
		return err
	} else if err != nil {
		return clitext.UsageError(usage)
	}
	pos := flags.Args()
	if sub == "list" && len(pos) != 0 {
		return clitext.UsageError(usage)
	}
	if sub != "list" && len(pos) != 1 {
		return clitext.UsageError(usage)
	}

	base, token, err := resolvePoolEndpoint(*hubFlag, *tokenFile)
	if err != nil {
		return err
	}

	switch sub {
	case "list":
		var resp struct {
			Todos []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
				State string `json:"state"`
			} `json:"todos"`
		}
		if err := ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/todos", nil, nil, &resp); err != nil {
			return err
		}
		var out []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			State string `json:"state"`
		}
		for _, td := range resp.Todos {
			isDone := td.State == "done" || td.State == "closed"
			if stateFilter == "open" && isDone {
				continue
			}
			if stateFilter == "done" && !isDone {
				continue
			}
			out = append(out, td)
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out)
		}
		if len(out) == 0 {
			fmt.Fprintln(stdout, "No todos.")
			return nil
		}
		for _, td := range out {
			fmt.Fprintf(stdout, "%s\t[%s]\t%s\n", td.ID, td.State, td.Title)
		}
		return nil

	case "show":
		id := strings.TrimSpace(pos[0])
		if !hubclient.ValidID(id) {
			return clitext.UsageError("invalid todo id")
		}
		var out map[string]any
		if err := ctlJSON(ctx, base, token, http.MethodGet, "/api/v1/todos/"+url.PathEscape(id), nil, nil, &out); err != nil {
			return err
		}
		return writeIndentedJSON(stdout, out)

	case "add":
		payload := map[string]any{"title": strings.TrimSpace(pos[0])}
		if note != "" {
			payload["note"] = note
		}
		var out map[string]any
		if err := ctlJSON(ctx, base, token, http.MethodPost, "/api/v1/todos", nil, payload, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeIndentedJSON(stdout, out)
		}
		if td, ok := out["todo"].(map[string]any); ok {
			fmt.Fprintf(stdout, "created todo %v: %v\n", td["id"], td["title"])
			return nil
		}
		fmt.Fprintf(stdout, "created todo %v\n", out["id"])
		return nil

	case "done", "reopen":
		id := strings.TrimSpace(pos[0])
		if !hubclient.ValidID(id) {
			return clitext.UsageError("invalid todo id")
		}
		targetState := "done"
		if sub == "reopen" {
			targetState = "open"
		}
		if err := ctlJSON(ctx, base, token, http.MethodPatch, "/api/v1/todos/"+url.PathEscape(id), nil, map[string]any{"state": targetState}, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "updated todo %s -> %s\n", id, targetState)
		return nil
	}
	return nil
}
