package repositorywire

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// Compile-time locks for the tightened mirror fields and the intentionally unchanged fields.
var (
	_ RepositoryID = MirrorEnsureRequest{}.RepoID
	_ RepositoryID = MirrorStatusRequest{}.RepoID
	_ RepositoryID = MirrorRemoveRequest{}.RepoID
	_ RepositoryID = MirrorInfo{}.RepoID
	_ RepositoryID = MirrorRemoveResponse{}.RepoID
	_ RepositoryID = RepoMirrorRecord{}.RepoID
	_ time.Time    = MirrorInfo{}.LastSyncedAt
	_ time.Time    = RepoMirrorRecord{}.LastSyncedAt
	_ time.Time    = RepoMirrorRecord{}.NextSyncAt
	_ string       = MirrorInfo{}.Error
	_ string       = RepoMirrorRecord{}.LastError
	_ string       = RepoMirrorSyncUpdate{}.LastError
	_ *time.Time   = RepoMirrorSyncUpdate{}.LastSyncedAt
	_ *time.Time   = RepoMirrorSyncUpdate{}.NextSyncAt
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

func TestMirrorLegacyJSONExactBytes(t *testing.T) {
	syncedAt := time.Date(2026, 11, 30, 12, 0, 0, 123456789, time.UTC)
	nextSyncAt := time.Date(2026, 11, 30, 12, 30, 0, 0, time.UTC)
	updatedAt := time.Date(2026, 11, 30, 12, 1, 0, 0, time.UTC)

	// Each expected string is the exact byte sequence emitted by the legacy struct definitions.
	for _, tc := range []struct {
		name  string
		value any
		want  string
	}{
		{
			name: "ensure request",
			value: MirrorEnsureRequest{
				RepoID: "repo_web", CloneURL: "https://example.invalid/web.git", TTLSeconds: 300, Force: true,
			},
			want: `{"repo_id":"repo_web","identity":{"provider":"","instance_url":"","path":"","canonical_url":""},"clone_url":"https://example.invalid/web.git","ttl_seconds":300,"force":true}`,
		},
		{
			name:  "status request",
			value: MirrorStatusRequest{RepoID: "repo_web"},
			want:  `{"repo_id":"repo_web"}`,
		},
		{
			name:  "remove request",
			value: MirrorRemoveRequest{RepoID: "repo_web"},
			want:  `{"repo_id":"repo_web"}`,
		},
		{
			name: "mirror info",
			value: MirrorInfo{
				RepoID: "repo_web", Path: "/mirrors/repo_web.git", Exists: true,
				CloneURL: "https://example.invalid/web.git", DefaultRef: "refs/heads/main",
				HeadCommit: "0123456789abcdef0123456789abcdef01234567", LastSyncedAt: syncedAt,
				DiskBytes: 8192, Fetched: true, Coalesced: true, SkippedReason: "ttl_fresh", Error: "transient failure",
			},
			want: `{"repo_id":"repo_web","path":"/mirrors/repo_web.git","exists":true,"clone_url":"https://example.invalid/web.git","default_ref":"refs/heads/main","head_commit":"0123456789abcdef0123456789abcdef01234567","last_synced_at":"2026-11-30T12:00:00.123456789Z","disk_bytes":8192,"fetched":true,"coalesced":true,"skipped_reason":"ttl_fresh","error":"transient failure"}`,
		},
		{
			name:  "remove response",
			value: MirrorRemoveResponse{RepoID: "repo_web", Removed: true, FreedBytes: 4096},
			want:  `{"repo_id":"repo_web","removed":true,"freed_bytes":4096}`,
		},
		{
			name: "mirror record",
			value: RepoMirrorRecord{
				MachineID: "dev1", RepoID: "repo_web", Enabled: true, AutoSync: true,
				SyncIntervalMinutes: 30, LastSyncedAt: syncedAt,
				LastHeadCommit: "0123456789abcdef0123456789abcdef01234567", LastDefaultRef: "refs/heads/main",
				LastError: "transient failure", DiskBytes: 8192, ConsecutiveFailures: 2,
				NextSyncAt: nextSyncAt, UpdatedAt: updatedAt,
			},
			want: `{"machine_id":"dev1","repo_id":"repo_web","enabled":true,"auto_sync":true,"sync_interval_minutes":30,"last_synced_at":"2026-11-30T12:00:00.123456789Z","last_head_commit":"0123456789abcdef0123456789abcdef01234567","last_default_ref":"refs/heads/main","last_error":"transient failure","disk_bytes":8192,"consecutive_failures":2,"next_sync_at":"2026-11-30T12:30:00Z","updated_at":"2026-11-30T12:01:00Z"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tc.want {
				t.Fatalf("legacy JSON bytes changed:\n got %s\nwant %s", raw, tc.want)
			}
		})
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
		LastSyncedAt:        syncedAt,
		LastHeadCommit:      "0123456789abcdef0123456789abcdef01234567",
		LastDefaultRef:      "refs/heads/main",
		LastError:           "transient failure",
		DiskBytes:           8192,
		ConsecutiveFailures: 2,
		NextSyncAt:          nextSyncAt,
		UpdatedAt:           updatedAt,
	}

	var machineID wireids.MachineID = want.MachineID
	var repoID RepositoryID = want.RepoID
	if machineID != "dev1" || repoID != "repo_web" {
		t.Fatalf("unexpected typed IDs: machine=%q repo=%q", machineID, repoID)
	}

	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal RepoMirrorRecord: %v", err)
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
		!got.LastSyncedAt.Equal(syncedAt) || !got.NextSyncAt.Equal(nextSyncAt) {
		t.Fatalf("round-trip mismatch:\n got: %+v\nwant: %+v", got, want)
	}
}

func TestMirrorZeroValuesAndOmitzero(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		want  string
	}{
		{name: "status request", value: MirrorStatusRequest{}, want: `{}`},
		{name: "mirror info", value: MirrorInfo{}, want: `{"repo_id":"","exists":false,"disk_bytes":0}`},
		{
			name:  "mirror record",
			value: RepoMirrorRecord{},
			want:  `{"machine_id":"","repo_id":"","enabled":false,"auto_sync":false,"sync_interval_minutes":0,"disk_bytes":0,"consecutive_failures":0,"updated_at":"0001-01-01T00:00:00Z"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tc.want {
				t.Fatalf("zero-value JSON = %s, want %s", raw, tc.want)
			}
		})
	}
}

func TestMirrorNullClearsAndAbsentTimesPreserveLegacyBehavior(t *testing.T) {
	syncedAt := time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC)
	nextSyncAt := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

	info := MirrorInfo{LastSyncedAt: syncedAt}
	if err := json.Unmarshal([]byte(`{"last_synced_at": null}`), &info); err != nil {
		t.Fatalf("unmarshal null MirrorInfo.LastSyncedAt: %v", err)
	}
	if !info.LastSyncedAt.IsZero() {
		t.Fatalf("null MirrorInfo.LastSyncedAt = %v, want zero", info.LastSyncedAt)
	}

	decoded := RepoMirrorRecord{LastSyncedAt: syncedAt, NextSyncAt: nextSyncAt}
	const legacy = `{"machine_id":"node-1","repo_id":"repo_api","enabled":false,"auto_sync":false,"sync_interval_minutes":30,"last_synced_at":null,"disk_bytes":0,"consecutive_failures":0,"next_sync_at":null,"updated_at":"2026-11-30T00:00:00Z"}`
	if err := json.Unmarshal([]byte(legacy), &decoded); err != nil {
		t.Fatalf("unmarshal null mirror record times: %v", err)
	}
	if decoded.MachineID != wireids.MachineID("node-1") || decoded.RepoID != RepositoryID("repo_api") {
		t.Fatalf("unexpected decoded IDs: %+v", decoded)
	}
	if !decoded.LastSyncedAt.IsZero() || !decoded.NextSyncAt.IsZero() || decoded.LastError != "" {
		t.Fatalf("explicit null did not clear optional fields: %+v", decoded)
	}

	absent := RepoMirrorRecord{LastSyncedAt: syncedAt, NextSyncAt: nextSyncAt}
	if err := json.Unmarshal([]byte(`{"repo_id":"repo_api"}`), &absent); err != nil {
		t.Fatalf("unmarshal absent mirror record times: %v", err)
	}
	if !absent.LastSyncedAt.Equal(syncedAt) || !absent.NextSyncAt.Equal(nextSyncAt) {
		t.Fatalf("absent times did not retain their previous values: %+v", absent)
	}
}
