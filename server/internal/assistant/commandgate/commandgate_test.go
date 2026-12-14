package commandgate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// readTestPolicy reads assistant.command_gate from a manager.json the way the assistant's ReadPolicy does for these
// files: the zero policy when the section is absent, an error when the JSON is broken.
func readTestPolicy(file string) (proto.CommandGatePolicy, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return proto.CommandGatePolicy{}, err
	}
	var c struct {
		Assistant *struct {
			CommandGate *proto.CommandGatePolicy `json:"command_gate"`
		} `json:"assistant"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return proto.CommandGatePolicy{}, err
	}
	if c.Assistant == nil || c.Assistant.CommandGate == nil {
		return proto.CommandGatePolicy{}, nil
	}
	return *c.Assistant.CommandGate, nil
}

func TestCommandGatePolicyWireOmitZero(t *testing.T) {
	raw, err := json.Marshal(proto.AssistantLark{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}" {
		t.Fatalf("zero AssistantLark marshaled as %s, want {}", raw)
	}

	withPolicy := proto.AssistantLark{
		Policy: proto.CommandGatePolicy{AllowLocalDownloadPaths: true},
	}
	raw, err = json.Marshal(withPolicy)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"policy":{"allow_local_download_paths":true}}`
	if string(raw) != want {
		t.Fatalf("AssistantLark with policy marshaled as %s, want %s", raw, want)
	}

	var decoded proto.AssistantLark
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, withPolicy) {
		t.Fatalf("round-trip = %+v, want %+v", decoded, withPolicy)
	}

	// Older manager payload without "policy" decodes to zero (strict defaults).
	var legacy proto.AssistantLark
	if err := json.Unmarshal([]byte(`{"prefer":"cli"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Policy != (proto.CommandGatePolicy{}) {
		t.Fatalf("legacy decode policy = %+v, want zero", legacy.Policy)
	}
}

func TestReadCommandGatePolicyAndStatCache(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "manager.json")

	// Malformed JSON on initial read -> fails closed to zero policy.
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":`), 0o600); err != nil {
		t.Fatal(err)
	}
	var cache policyCache
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, format) }
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("initial invalid json: policy=%+v dirty=%v", p, dirty)
	}
	if len(logs) != 1 {
		t.Fatalf("initial invalid json log count = %d, want 1", len(logs))
	}
	// Unchanged broken file does not re-log.
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("repeated invalid json: policy=%+v dirty=%v", p, dirty)
	}
	if len(logs) != 1 {
		t.Fatalf("unchanged invalid json should not spam logs: count = %d", len(logs))
	}

	// Valid policy -> loads true, establishes baseline on first valid read.
	t1 := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t1, t1)
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); !p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("first valid read: policy=%+v dirty=%v", p, dirty)
	}

	// Subsequent invalid JSON -> preserves last valid policy (true) without triggering invalidation.
	t2 := t1.Add(2 * time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t2, t2)
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); !p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("parse failure should preserve last valid policy: policy=%+v dirty=%v", p, dirty)
	}

	// Fixed back to false -> marks dirty and transitions cleanly.
	t3 := t2.Add(2 * time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":false}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t3, t3)
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); p.AllowLocalDownloadPaths || !dirty {
		t.Fatalf("switch back to false: policy=%+v dirty=%v", p, dirty)
	}
	target, pending := cache.pendingBroadcast()
	if !pending {
		t.Fatal("expected pending broadcast after policy transition")
	}
	cache.commitBroadcast(target)
	if _, pending := cache.pendingBroadcast(); pending {
		t.Fatal("pending broadcast should be cleared after commit")
	}

	// Switching to true then deleting the file resets to zero policy and marks dirty.
	t4 := t3.Add(2 * time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t4, t4)
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); !p.AllowLocalDownloadPaths || !dirty {
		t.Fatalf("switch to true: policy=%+v dirty=%v", p, dirty)
	}
	target, pending = cache.pendingBroadcast()
	if !pending {
		t.Fatal("expected pending broadcast before removing the file")
	}
	cache.commitBroadcast(target)

	if err := os.Remove(cfgFile); err != nil {
		t.Fatal(err)
	}
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); p.AllowLocalDownloadPaths || !dirty {
		t.Fatalf("deleted file should reset to zero and mark dirty: policy=%+v dirty=%v", p, dirty)
	}
}

type fakeGateHost struct {
	file         string
	invalidated  int
	invalidateFn func(context.Context) error
}

func (host *fakeGateHost) ConfigFile() string { return host.file }
func (host *fakeGateHost) ReadPolicy(file string) (proto.CommandGatePolicy, error) {
	return readTestPolicy(file)
}
func (host *fakeGateHost) InvalidateLark(ctx context.Context) error {
	host.invalidated++
	return host.invalidateFn(ctx)
}
func (host *fakeGateHost) Logf(string, ...any) {}

func TestComponentSyncRetriesInvalidateLarkAfterTransientFailure(t *testing.T) {
	const initial = `{"assistant":{"command_gate":{"allow_local_download_paths":false}}}`
	const first = `{"assistant":{"command_gate":{"allow_local_download_paths":true}}}`
	const next = `{"assistant":{"command_gate":{"allow_local_download_paths":true,"relax_non_gated_bypass_scripts":true}}}`
	writeAt := func(t *testing.T, file, raw string, stamp time.Time) {
		t.Helper()
		if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	drainWake := func(comp *Component) bool {
		select {
		case <-comp.wake:
			return true
		default:
			return false
		}
	}
	start := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	ctx := context.Background()
	t.Run("command_gate policy retries on next Sync without wake spin", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "manager.json")
		writeAt(t, file, initial, start)
		fail := true
		host := &fakeGateHost{file: file, invalidateFn: func(context.Context) error {
			if fail {
				return errors.New("temporary node rpc failure")
			}
			return nil
		}}
		comp := New(host)
		writeAt(t, file, first, start.Add(2*time.Second))
		if comp.Sync(ctx, false) || host.invalidated != 1 {
			t.Fatalf("first failing Sync: invalidated=%d", host.invalidated)
		}
		drainWake(comp)
		if !comp.Policy().AllowLocalDownloadPaths || drainWake(comp) {
			t.Fatal("expected the updated local policy without a wake for the deferred broadcast")
		}
		writeAt(t, file, next, start.Add(4*time.Second))
		if !comp.Policy().RelaxNonGatedBypassScripts || !drainWake(comp) {
			t.Fatal("fresh policy edit did not reload and wake the loop while the prior failure was deferred")
		}
		if comp.Sync(ctx, false) || host.invalidated != 2 {
			t.Fatalf("second failing Sync: invalidated=%d", host.invalidated)
		}
		fail = false
		if !comp.Sync(ctx, false) || host.invalidated != 3 {
			t.Fatalf("recovery Sync did not retry InvalidateLark: invalidated=%d", host.invalidated)
		}
		if comp.Sync(ctx, false) || host.invalidated != 3 {
			t.Fatalf("settled Sync triggered extra invalidation: invalidated=%d", host.invalidated)
		}
	})
	t.Run("concurrent policy reload during in-flight InvalidateLark is not lost", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "manager.json")
		writeAt(t, file, initial, start)
		host := &fakeGateHost{file: file}
		comp := New(host)
		host.invalidateFn = func(context.Context) error {
			if host.invalidated == 1 {
				writeAt(t, file, next, start.Add(4*time.Second))
				_ = comp.Policy()
			}
			return nil
		}
		writeAt(t, file, first, start.Add(2*time.Second))
		if !comp.Sync(ctx, false) || host.invalidated != 1 {
			t.Fatalf("v1 Sync: invalidated=%d", host.invalidated)
		}
		if !comp.Sync(ctx, false) || host.invalidated != 2 {
			t.Fatalf("v2 Sync after concurrent reload: invalidated=%d", host.invalidated)
		}
		if comp.Sync(ctx, false) || host.invalidated != 2 {
			t.Fatalf("settled Sync after v2: invalidated=%d", host.invalidated)
		}
	})
}
