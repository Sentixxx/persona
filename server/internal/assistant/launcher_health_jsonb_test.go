package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type jsonbSafeHealthStore struct {
	*memStore
	test *testing.T
}

func (store *jsonbSafeHealthStore) service() *Service {
	return New(Options{Hub: newFakeHub(), Store: func() Store { return store }, Logf: testLogf(store.test)})
}

func (store *jsonbSafeHealthStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == launchersHealthKey {
		raw, err := json.Marshal(value)
		if err != nil || jsonContainsPostgresJSONBNUL(raw) {
			store.test.Errorf("invalid launcher health JSONB: %v, %s", err, raw)
		}
	}
	return store.memStore.PutSetting(ctx, key, value)
}

func TestChannelHealthKeyJSONBSafeAndCollisionFree(t *testing.T) {
	if got := channelHealthKey("box", proto.NativeChannel("claude")); got != "box|native:claude" {
		t.Fatalf("unexpected standard key %q", got)
	}
	seen := map[string]bool{}
	for _, pair := range [][2]string{{"a|b", "c"}, {"a", "b|c"}, {"a%7Cb", "c"}, {"worker/a", "b"}, {"worker", "a/b"}, {"m", ""}, {"", "m"}, {"m\x001", "c\x002"}} {
		key := channelHealthKey(pair[0], pair[1])
		if seen[key] || strings.ContainsRune(key, '\x00') {
			t.Fatalf("unsafe or duplicate key %q", key)
		}
		seen[key] = true
	}
}

func TestLauncherHealthLoadMigratesLegacyNULKeysAndStrings(t *testing.T) {
	store := &jsonbSafeHealthStore{memStore: &memStore{}, test: t}
	now := time.Now().UTC().Truncate(time.Second)
	seed := healthStore{
		Records: []LauncherHealth{{
			Machine: "box", Launcher: "work", Channel: proto.ShellChannel("work"), State: healthFailing,
			CheckedAt: now, Endpoints: []assistantwire.EndpointHealth{{Error: "bad\x00gateway"}},
			LimitModels: []string{"mod\x00el"}, LimitResets: map[string]time.Time{"mod\x00el": now.Add(time.Hour), "model": now},
			Repair: &LauncherFixed{Output: "cli\x00out"},
		}},
		Repairs:     []machineRepair{{Machine: "box", Launchers: []string{"wor\x00k"}, SessionID: "s\x001"}},
		Counted:     []countedStart{{Machine: "box", Session: "s\x001", At: now}},
		QuotaLimits: []accountQuotaLimit{{accountQuotaKey: accountQuotaKey{Machine: "box", Scope: "a\x00b"}, Reset: now.Add(time.Hour), Error: "e\x00rr"}},
	}
	if err := store.memStore.PutSetting(t.Context(), launchersHealthKey, seed); err != nil {
		t.Fatal(err)
	}
	service := store.service()
	if record, ok := service.launcherHealth(t.Context(), "box", proto.ShellChannel("work")); !ok || record.Launcher != "work" {
		t.Fatalf("missing migrated shell channel: %+v", record)
	}
	var saved healthStore
	if ok, err := store.Setting(t.Context(), launchersHealthKey, &saved); !ok || err != nil {
		t.Fatalf("read migrated records: %v", err)
	}
	if len(saved.Records) != 1 || len(saved.Counted) != 1 || len(saved.Repairs) != 1 || len(saved.QuotaLimits) != 1 {
		t.Fatalf("incomplete migrated store: %+v", saved)
	}
	record := saved.Records[0]
	if len(record.Endpoints) != 1 || record.Repair == nil || len(saved.Repairs[0].Launchers) != 1 ||
		!record.LimitResets["model"].Equal(now.Add(time.Hour)) || len(record.LimitResets) != 1 || record.Endpoints[0].Error != "badgateway" ||
		record.Repair.Output != "cliout" || saved.Counted[0].Session != "s1" || saved.Repairs[0].Launchers[0] != "work" || saved.QuotaLimits[0].Scope != "ab" {
		t.Fatalf("migration lost health data: %+v", saved)
	}
}

func TestLauncherHealthSaveSanitizesNULInExternalAndRepairOutputs(t *testing.T) {
	store := &jsonbSafeHealthStore{memStore: &memStore{}, test: t}
	service := store.service()
	ctx := t.Context()
	var writers sync.WaitGroup
	writers.Go(func() {
		service.recordHealth(ctx, "box", "ok-work", healthResult{ok: true, agent: "claude", model: "claude-\x00opus", scope: "acct-\x00ok", source: healthSourceCheck})
	})
	writers.Go(func() {
		service.recordHealth(ctx, "box", "work", healthResult{agent: "claude", scope: "acct-\x00a", err: "fatal:\x00 bad gateway literal \\u0000", source: healthSourceCheck})
		service.setHealthState(ctx, "box", "work", healthBlocked, "blocked\x00reason literal \\u0000", &LauncherFixed{
			Action: launcherRepairUpgrade, At: time.Now().UTC(), Output: "stderr:\x00 upgrade failed literal \\u0000",
		})
	})
	writers.Wait()
	restarted := store.service()
	if got, ok := restarted.launcherHealth(ctx, "box", "ok-work"); !ok || got.Model != "claude-opus" || got.QuotaScope != "acct-ok" {
		t.Fatalf("missing successful probe: %+v", got)
	}
	got, ok := restarted.launcherHealth(ctx, "box", "work")
	if !ok || got.QuotaScope != "acct-a" || !strings.Contains(got.BlockedReason, `\u0000`) || got.Repair == nil || got.Repair.Output != `stderr: upgrade failed literal \u0000` {
		t.Fatalf("missing repair evidence: %+v", got)
	}
}
