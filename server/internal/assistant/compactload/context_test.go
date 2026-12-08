package compactload

import (
	"fmt"
	"github.com/nwverse/persona/server/internal/transcript"
	"testing"
	"time"
)

func ptr(v int) *int { return &v }
func TestMainAutoCompactTokenThresholdMath(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mainWindow int
		idleTokens *int
		window     int
		want       int
	}{
		{"default 400k caps 1M Gemini window", 400000, nil, 1_048_576, 300_000},
		{"default 400k respects smaller 200k window", 400000, nil, 200_000, 150_000},
		{"default 400k respects 131k window", 400000, nil, 131_072, 98_304},
		{"default 400k applies when model window unknown", 400000, nil, 0, 300_000},
		{"main_compact_window=0 follows 1M model window", 0, nil, 1_048_576, 786_432},
		{"main_compact_window=0 follows 200k model window", 0, nil, 200_000, 150_000},
		{"main_compact_window=0 with unknown model window", 0, nil, 0, 0},
		{"custom main_compact_window=240k on 1M model", 240000, nil, 1_048_576, 180_000},
		{"custom main_compact_window=240k on 200k model", 240000, nil, 200_000, 150_000},
		{"saved idle_auto_compact_tokens overrides window ratio", 400000, ptr(210000), 1_048_576, 210_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Threshold(tc.idleTokens, tc.mainWindow, tc.window); got != tc.want {
				t.Fatalf("mainAutoCompactTokenThreshold(%+v, %d) = %d, want %d", tc.mainWindow, tc.window, got, tc.want)
			}
		})
	}
	if !Plausible(1_020_000, 1_048_576) {
		t.Fatal("1.02M tokens on a 1,048,576 Gemini window must be plausible")
	}
	if Plausible(1_700_000, 1_048_576) || Plausible(1_200_000, 0) {
		t.Fatal("impossible gateway token spike must be rejected")
	}
}

func TestMainAutoCompactRequestSampleFreshness(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		at    time.Time
		stale bool
	}{
		{"older peer without sampling evidence", time.Time{}, false}, {"request after input", now.Add(time.Second), false},
		{"request before input", now.Add(-time.Second), true}, {"request before compaction", now.Add(-2 * time.Minute), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plausible, stale := Evidence(200000, 1000000, tc.at, now, now.Add(-time.Minute))
			if !plausible || stale != tc.stale {
				t.Fatalf("plausible=%v stale=%v", plausible, stale)
			}
		})
	}
}
func TestMainAutoCompactReliableContextSuppressesEveryFallback(t *testing.T) {
	for _, tokens := range []int{197618, 259906} {
		plausible, stale := Evidence(tokens, 1000000, time.Time{}, time.Time{}, time.Time{})
		if !plausible || stale || tokens >= Threshold(nil, 400000, 1000000) {
			t.Fatalf("valid context %d must remain authoritative", tokens)
		}
	}
}
func TestMainAutoCompactCodexNativeRequestEvidence(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		first, next int
		stale       bool
	}{{"quota_replay_stays_stale", 100000, 100000, true}, {"equal_context_new_request_is_fresh", 100000, 200000, false}, {"older_peer_without_request_identity", 0, 0, false}} {
		t.Run(tc.name, func(t *testing.T) {
			var meta transcript.Meta
			sample := func(total int, at time.Time) {
				transcript.ParseLine(1, []byte(fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":%d},"last_token_usage":{"input_tokens":90000},"model_context_window":1000000}}}`, at.Format(time.RFC3339), total)), &meta)
			}
			sample(tc.first, now.Add(-time.Minute))
			sample(tc.next, now.Add(time.Second))
			plausible, stale := Evidence(meta.ContextTokens, 1000000, meta.ContextAt, now, time.Time{})
			if !plausible || stale != tc.stale {
				t.Fatalf("plausible=%v stale=%v at=%v", plausible, stale, meta.ContextAt)
			}
		})
	}
}
