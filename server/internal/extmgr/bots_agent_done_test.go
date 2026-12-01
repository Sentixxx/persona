package extmgr

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func agentDoneBotFeatures(t *testing.T, w *botWorld) map[string]any {
	t.Helper()
	code, out := w.do(t, "GET", "/api/v1/bots/feishu", "")
	if code != 200 {
		t.Fatalf("GET bot settings: %d, %v", code, out)
	}
	features, _ := out["features"].(map[string]any)
	return features
}

func TestBotAgentDoneSettingDefaultOff(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	features := agentDoneBotFeatures(t, w)
	on, ok := features["agent_done"].(bool)
	if !ok || on {
		t.Fatalf("default features = %v, want agent_done present and off", features)
	}
}

func TestBotAgentDoneSettingRoundTrip(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"features":{"agent_done":true}}`, true},
		{`{"features":{"agent_done":false}}`, false},
	} {
		if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", tc.body); code != 200 {
			t.Fatalf("PUT %s: %d, %v", tc.body, code, out)
		}
		features := agentDoneBotFeatures(t, w)
		if got, ok := features["agent_done"].(bool); !ok || got != tc.want || features["main"] != true || features["reports"] != true {
			t.Fatalf("after PUT %s: features = %v, want agent_done %v and unrelated switches preserved", tc.body, features, tc.want)
		}
	}

	// Partial PUT touching another feature must preserve agent_done=true.
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"agent_done":true}}`); code != 200 {
		t.Fatalf("PUT enable agent_done: %d, %v", code, out)
	}
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"agents":true}}`); code != 200 {
		t.Fatalf("PUT partial agents: %d, %v", code, out)
	}
	features := agentDoneBotFeatures(t, w)
	if features["agent_done"] != true || features["agents"] != true {
		t.Fatalf("after partial PUT agents=true: features = %v, want agent_done=true preserved", features)
	}
}

// Settings persisted before agent_done existed keep pushes on while reading agent_done as off,
// so existing configurations stop receiving routine background-agent completion noise by default.
func TestBotSettingsSavedBeforeAgentDoneReadOff(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	st := w.h.store.(*botStore)
	var saved FeishuBotSettings
	if ok, err := st.Setting(context.Background(), botSettingsKey, &saved); !ok || err != nil {
		t.Fatalf("read settings: ok %v, %v", ok, err)
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	var loose map[string]any
	if err := json.Unmarshal(raw, &loose); err != nil {
		t.Fatal(err)
	}
	features, _ := loose["features"].(map[string]any)
	delete(features, "agent_done")
	features["pushes"] = true
	if err := st.PutSetting(context.Background(), botSettingsKey, loose); err != nil {
		t.Fatal(err)
	}
	w.h.bots.mu.Lock()
	w.h.bots.loaded = false
	w.h.bots.mu.Unlock()
	got := agentDoneBotFeatures(t, w)
	if got["agent_done"] != false || got["pushes"] != true {
		t.Fatalf("settings saved before agent_done: %v, want agent_done off and pushes on", got)
	}
}

func TestChannelListIncludesAgentDoneSetting(t *testing.T) {
	needsLarkModule(t)
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(l), func(t *testing.T) {
			w := newChannelWorld(t)
			raw, _ := json.Marshal(nil)
			out, ok, err := w.h.AppCall(i18n.With(context.Background(), l), assistantwire.AppCall{
				AppID: assistantwire.AppChannels, Method: assistantwire.ChannelsList, Params: raw,
			})
			if !ok || err != nil {
				t.Fatalf("channels.list: handled %v, %v", ok, err)
			}
			res := map[string]any{}
			_ = json.Unmarshal(out, &res)
			found := false
			for _, c := range res["channels"].([]any) {
				m := c.(map[string]any)
				if m["id"] != "feishu" {
					continue
				}
				for _, f := range m["features"].([]any) {
					fm := f.(map[string]any)
					if fm["id"] != "agent_done" {
						continue
					}
					if fm["on"] != false || fm["title"] == "" || fm["title"] == "hub-channels.feature_agent_done" || fm["description"] == "" {
						t.Fatalf("%s agent_done setting = %v, want labelled and off", l, fm)
					}
					found = true
				}
			}
			if !found {
				t.Fatalf("%s: agent_done switch missing from channels.list", l)
			}
		})
	}
}

func TestConfigureFeishuAcceptsAgentDoneSwitch(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	if err := w.h.configureFeishu(w.ctx, nil, map[string]bool{"agent_done": true}); err != nil {
		t.Fatal(err)
	}
	features := agentDoneBotFeatures(t, w)
	if features["agent_done"] != true || features["pushes"] != false {
		t.Fatalf("after configure agent_done=true: %v", features)
	}
	if err := w.h.configureFeishu(w.ctx, nil, map[string]bool{"agent_done": false}); err != nil {
		t.Fatal(err)
	}
	if features := agentDoneBotFeatures(t, w); features["agent_done"] != false {
		t.Fatalf("after configure agent_done=false: %v", features)
	}
}
