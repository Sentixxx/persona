package proto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestHotUpdateOptionalWireFields(t *testing.T) {
	var old NodeInfo
	if err := json.Unmarshal([]byte(`{"version":"old"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Runners != nil || old.RunnersBefore != nil || old.RunnersReattached != nil {
		t.Fatal("legacy node gained handover evidence")
	}
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "runners") {
		t.Fatalf("optional fields emitted: %s", raw)
	}
	zero := 0
	info := NodeInfo{Runners: []NodeRunner{{Session: "conversation", RunnerVersion: "v1", Protocol: 1, Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}, RunnersBefore: &zero, RunnersReattached: &zero}
	raw, err = json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var decoded NodeInfo
	if err = json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.RunnersBefore == nil || decoded.RunnersReattached == nil || len(decoded.Runners) != 1 || decoded.Runners[0].Session != "conversation" {
		t.Fatalf("lost optional handover evidence: %s", raw)
	}
	// A legacy consumer accepts the additive payload and an unfamiliar phase.
	var legacy struct {
		Version string `json:"version"`
	}
	if err = json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	var machine Machine
	if err = json.Unmarshal([]byte(`{"deploy_phase":"switching","legacy_runners":2}`), &machine); err != nil || machine.DeployPhase != "switching" || machine.LegacyRunners != 2 {
		t.Fatalf("machine decode: %+v %v", machine, err)
	}
}
