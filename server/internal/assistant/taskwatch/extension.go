package taskwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Extension watches an object a command provider defines (extension_watch). Target: {"provider": "<name>", ...}, the
// rest of the object being the provider's own. The provider keeps its own cursor and reports events; the core keeps
// the cursor, deduplicates by event key and routes the event.
type Extension struct {
	commands func() []CommandConfig
	run      CommandRunner
}

// NewExtension serves extension_watch through the providers commands lists; run executes them (nil: ExecRunner).
func NewExtension(commands func() []CommandConfig, run CommandRunner) Extension {
	return Extension{commands: commands, run: run}
}

// Kind is extension_watch.
func (Extension) Kind() string { return KindExtension }

func (x Extension) provider(name string) (CommandConfig, bool) {
	if x.commands == nil {
		return CommandConfig{}, false
	}
	for _, c := range x.commands() {
		if c.Name == name && serves(c, KindExtension) {
			return c, true
		}
	}
	return CommandConfig{}, false
}

// Normalize requires a configured provider serving extension_watch and keys the binding by the canonical target.
func (x Extension) Normalize(raw json.RawMessage, cond Condition) (json.RawMessage, string, error) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, "", errors.New("target: a JSON object with provider")
	}
	name, _ := obj["provider"].(string)
	name = strings.TrimSpace(name)
	if _, ok := x.provider(name); !ok {
		return nil, "", fmt.Errorf("target.provider %q: no configured watch provider serves extension_watch", name)
	}
	obj["provider"] = name
	out, err := json.Marshal(obj) // map keys sort: a canonical key
	if err != nil {
		return nil, "", err
	}
	if len(out) > 4096 {
		return nil, "", errors.New("target: at most 4 KiB")
	}
	return out, name + ":" + string(out), nil
}

// Observe asks the provider with the saved cursor.
func (x Extension) Observe(ctx context.Context, w Watch, _ time.Time) (Observation, error) {
	var head struct {
		Provider string `json:"provider"`
	}
	if err := json.Unmarshal(w.Target, &head); err != nil {
		return Observation{}, err
	}
	c, ok := x.provider(head.Provider)
	if !ok {
		return Observation{}, fmt.Errorf("watch provider %s is no longer configured", head.Provider)
	}
	resp, err := callCommand(ctx, c, x.run, CommandRequest{Version: CommandProtocolVersion, Op: "observe", Kind: KindExtension,
		Target: w.Target, Condition: w.Condition, Cursor: w.Cursor})
	if err != nil {
		return Observation{}, err
	}
	obs := Observation{Cursor: resp.Cursor}
	if len(obs.Cursor) > 64<<10 {
		return Observation{}, fmt.Errorf("watch provider %s: cursor exceeds 64 KiB", c.Name)
	}
	if e := resp.Event; e != nil {
		if strings.TrimSpace(e.Key) == "" || strings.TrimSpace(e.Summary) == "" {
			return Observation{}, fmt.Errorf("watch provider %s: an event needs a key and a summary", c.Name)
		}
		if len(w.Cursor) == 0 {
			return obs, nil // the first answer is the baseline
		}
		obs.Event = &Event{Key: KindExtension + ":" + c.Name + ":" + clip(e.Key, 200), Summary: clip(e.Summary, 2000), Changes: e.Changes}
	}
	if len(obs.Cursor) == 0 {
		obs.Cursor = json.RawMessage(`{"observed":true}`)
	}
	return obs, nil
}
