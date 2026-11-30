package repositorywire

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

func TestMirrorValidationHelpers(t *testing.T) {
	for _, valid := range []string{"repo_web", "web", "repo-1.2", "A0_b-c.d"} {
		if !ValidateMirrorRepoID(valid) {
			t.Errorf("expected repo id %q valid", valid)
		}
	}
	for _, bad := range []string{"", ".", "..", "../a", "a/b", "a\\b", ".hidden", "repo..x", "CON", "NUL.txt", "repo."} {
		if ValidateMirrorRepoID(bad) {
			t.Errorf("expected repo id %q invalid", bad)
		}
	}
	for _, valid := range []string{"dev1", "mac-studio.local:1", "node_01"} {
		if !ValidateMirrorMachineID(valid) {
			t.Errorf("expected machine id %q valid", valid)
		}
	}
	for _, bad := range []string{"", "a/b", "a b", "machine\n1"} {
		if ValidateMirrorMachineID(bad) {
			t.Errorf("expected machine id %q invalid", bad)
		}
	}
	if got, err := NormalizeMirrorTTLSeconds(0); err != nil || got != DefaultMirrorFetchTTLSeconds {
		t.Fatalf("default TTL: got %d err %v", got, err)
	}
	if got, err := NormalizeMirrorTTLSeconds(60); err != nil || got != 60 {
		t.Fatalf("explicit TTL: got %d err %v", got, err)
	}
	for _, bad := range []int{-1, MaxMirrorFetchTTLSeconds + 1} {
		if _, err := NormalizeMirrorTTLSeconds(bad); err == nil {
			t.Errorf("expected TTL %d invalid", bad)
		}
	}
	if got, err := NormalizeMirrorSyncIntervalMinutes(0); err != nil || got != DefaultMirrorSyncIntervalMinutes {
		t.Fatalf("default interval: got %d err %v", got, err)
	}
	if got, err := NormalizeMirrorSyncIntervalMinutes(45); err != nil || got != 45 {
		t.Fatalf("explicit interval: got %d err %v", got, err)
	}
	for _, bad := range []int{-1, 5, MinMirrorSyncIntervalMinutes - 1, MaxMirrorSyncIntervalMinutes + 1} {
		if _, err := NormalizeMirrorSyncIntervalMinutes(bad); err == nil {
			t.Errorf("expected interval %d invalid", bad)
		}
	}
}

func TestRepoMirrorRecordTypedIDsAndJSONCompat(t *testing.T) {
	syncedAt := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	nextSyncAt := time.Date(2026, 11, 30, 12, 30, 0, 0, time.UTC)
	updatedAt := time.Date(2026, 11, 30, 12, 1, 0, 0, time.UTC)

	want := RepoMirrorRecord{
		MachineID:           wireids.MachineID("dev1"),
		RepoID:              RepositoryID("repo_web"),
		Enabled:             true,
		AutoSync:            true,
		SyncIntervalMinutes: 30,
		LastSyncedAt:        &syncedAt,
		LastHeadCommit:      "0123456789abcdef0123456789abcdef01234567",
		LastDefaultRef:      "refs/heads/main",
		LastError:           "transient failure",
		DiskBytes:           8192,
		ConsecutiveFailures: 2,
		NextSyncAt:          &nextSyncAt,
		UpdatedAt:           updatedAt,
	}

	// Pin exact strong field types at compile time.
	var machineID wireids.MachineID = want.MachineID
	var repoID RepositoryID = want.RepoID
	if machineID != "dev1" || repoID != "repo_web" {
		t.Fatalf("unexpected typed IDs: machine=%q repo=%q", machineID, repoID)
	}

	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal RepoMirrorRecord: %v", err)
	}

	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal raw map: %v", err)
	}
	if fields["machine_id"] != "dev1" || fields["repo_id"] != "repo_web" {
		t.Fatalf("wire ID JSON changed: machine_id=%v repo_id=%v", fields["machine_id"], fields["repo_id"])
	}

	var got RepoMirrorRecord
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal RepoMirrorRecord: %v", err)
	}
	if got.MachineID != want.MachineID || got.RepoID != want.RepoID ||
		got.Enabled != want.Enabled || got.AutoSync != want.AutoSync ||
		got.SyncIntervalMinutes != want.SyncIntervalMinutes ||
		got.LastHeadCommit != want.LastHeadCommit || got.LastDefaultRef != want.LastDefaultRef ||
		got.LastError != want.LastError || got.DiskBytes != want.DiskBytes ||
		got.ConsecutiveFailures != want.ConsecutiveFailures ||
		!got.UpdatedAt.Equal(want.UpdatedAt) ||
		got.LastSyncedAt == nil || !got.LastSyncedAt.Equal(syncedAt) ||
		got.NextSyncAt == nil || !got.NextSyncAt.Equal(nextSyncAt) {
		t.Fatalf("round-trip mismatch:\n got: %+v\nwant: %+v", got, want)
	}
}

func TestRepoMirrorRecordZeroValueAndOmitempty(t *testing.T) {
	raw, err := json.Marshal(RepoMirrorRecord{})
	if err != nil {
		t.Fatalf("marshal zero RepoMirrorRecord: %v", err)
	}

	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal zero map: %v", err)
	}
	for _, required := range []string{
		"machine_id", "repo_id", "enabled", "auto_sync",
		"sync_interval_minutes", "disk_bytes", "consecutive_failures", "updated_at",
	} {
		if _, ok := fields[required]; !ok {
			t.Errorf("expected key %q present in zero-value JSON %s", required, raw)
		}
	}
	if fields["machine_id"] != "" || fields["repo_id"] != "" {
		t.Errorf("expected empty string IDs in zero-value JSON, got machine_id=%v repo_id=%v", fields["machine_id"], fields["repo_id"])
	}
	for _, omitted := range []string{
		"last_synced_at", "last_head_commit", "last_default_ref", "last_error", "next_sync_at",
	} {
		if _, ok := fields[omitted]; ok {
			t.Errorf("expected omitempty key %q absent in zero-value JSON %s", omitted, raw)
		}
	}

	var decoded RepoMirrorRecord
	if err := json.Unmarshal([]byte(`{"machine_id":"node-1","repo_id":"repo_api","enabled":false,"auto_sync":false,"sync_interval_minutes":30,"disk_bytes":0,"consecutive_failures":0,"updated_at":"2026-11-30T00:00:00Z"}`), &decoded); err != nil {
		t.Fatalf("unmarshal minimal wire payload: %v", err)
	}
	if decoded.MachineID != wireids.MachineID("node-1") || decoded.RepoID != RepositoryID("repo_api") {
		t.Fatalf("unexpected decoded IDs: %+v", decoded)
	}
	if decoded.LastSyncedAt != nil || decoded.NextSyncAt != nil || decoded.LastError != "" {
		t.Fatalf("expected nil/empty optional fields: %+v", decoded)
	}
}
