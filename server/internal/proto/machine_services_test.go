package proto

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Compile-time type locks for tightened machine service wire fields.
var (
	_ ServiceKind  = ServiceManagerStatus{}.Kind
	_ ServiceKind  = MachineServiceItem{}.Kind
	_ ServiceID    = MachineServiceItem{}.ID
	_ ServiceState = MachineServiceItem{}.State
	_ string       = MachineServiceItem{}.Status
	_ ServiceKind  = MachineServiceLogsParams{}.Kind
	_ ServiceID    = MachineServiceLogsParams{}.ID
	_ ServiceKind  = MachineServiceLogsResult{}.Kind
	_ ServiceID    = MachineServiceLogsResult{}.ID
	_ ServiceKind  = MachineServiceActionParams{}.Kind
	_ ServiceID    = MachineServiceActionParams{}.ID
	_ ServiceKind  = MachineServiceActionResult{}.Kind
	_ ServiceID    = MachineServiceActionResult{}.ID
)

func TestServiceKindAndValidateServiceKind(t *testing.T) {
	wantKinds := []ServiceKind{ServiceKindSystemd, ServiceKindLaunchd, ServiceKindDocker}
	if !reflect.DeepEqual(ServiceKinds, wantKinds) {
		t.Fatalf("ServiceKinds = %v, want %v", ServiceKinds, wantKinds)
	}
	for _, k := range ServiceKinds {
		if !k.Valid() {
			t.Errorf("ServiceKind(%q).Valid() = false, want true", k)
		}
		if got := k.String(); got != string(k) {
			t.Errorf("ServiceKind(%q).String() = %q, want %q", k, got, string(k))
		}
		if err := ValidateServiceKind(k); err != nil {
			t.Errorf("ValidateServiceKind(%q) = %v, want nil", k, err)
		}
	}
	for _, k := range []ServiceKind{"", "unknown", "SYSTEMD", "podman"} {
		if k.Valid() {
			t.Errorf("ServiceKind(%q).Valid() = true, want false", k)
		}
		if got := k.String(); got != string(k) {
			t.Errorf("ServiceKind(%q).String() = %q, want %q", k, got, string(k))
		}
		if err := ValidateServiceKind(k); err == nil {
			t.Errorf("ValidateServiceKind(%q) = nil, want error", k)
		}
	}
}

func TestServiceStateEnum(t *testing.T) {
	wantStates := []ServiceState{
		ServiceStateRunning,
		ServiceStateStopped,
		ServiceStateFailed,
		ServiceStateActivating,
		ServiceStateUnknown,
	}
	if !reflect.DeepEqual(ServiceStates, wantStates) {
		t.Fatalf("ServiceStates = %v, want %v", ServiceStates, wantStates)
	}
	for _, s := range ServiceStates {
		if !s.Valid() {
			t.Errorf("ServiceState(%q).Valid() = false, want true", s)
		}
		if got := s.String(); got != string(s) {
			t.Errorf("ServiceState(%q).String() = %q, want %q", s, got, string(s))
		}
	}
	for _, s := range []ServiceState{"", "degraded", "RUNNING", "exited"} {
		if s.Valid() {
			t.Errorf("ServiceState(%q).Valid() = true, want false", s)
		}
		if got := s.String(); got != string(s) {
			t.Errorf("ServiceState(%q).String() = %q, want %q", s, got, string(s))
		}
	}
}

func TestServiceIDString(t *testing.T) {
	if got := ServiceID("redis.service").String(); got != "redis.service" {
		t.Errorf("ServiceID.String() = %q, want %q", got, "redis.service")
	}
	if got := ServiceID("").String(); got != "" {
		t.Errorf("ServiceID(\"\").String() = %q, want empty", got)
	}
}

func TestMachineServicesJSONRoundTrip(t *testing.T) {
	report := MachineServicesReport{
		At: 1700000000,
		OS: "linux",
		Managers: []ServiceManagerStatus{
			{Kind: ServiceKindSystemd, Available: true},
			{Kind: ServiceKindDocker, Available: false, Unavailable: "docker not found"},
		},
		Services: []MachineServiceItem{
			{
				Kind:        ServiceKindSystemd,
				ID:          "redis.service",
				Name:        "redis.service",
				State:       ServiceStateRunning,
				SubState:    "running",
				Status:      "active (running)",
				Description: "Redis server",
				PID:         4242,
				Protected:   true,
				ProtectNote: "guarded",
			},
		},
		Containers: []MachineServiceItem{
			{
				Kind:        ServiceKindDocker,
				ID:          "abcdef123456",
				Name:        "web",
				State:       ServiceStateStopped,
				SubState:    "exited",
				Status:      "Exited (0) 3 hours ago",
				Description: "nginx:1.27",
			},
		},
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal MachineServicesReport: %v", err)
	}
	var gotReport MachineServicesReport
	if err := json.Unmarshal(raw, &gotReport); err != nil {
		t.Fatalf("unmarshal MachineServicesReport: %v", err)
	}
	if !reflect.DeepEqual(gotReport, report) {
		t.Fatalf("MachineServicesReport round-trip = %#v, want %#v", gotReport, report)
	}

	logsParams := MachineServiceLogsParams{Kind: ServiceKindLaunchd, ID: "com.example.worker", Lines: 200}
	raw, err = json.Marshal(logsParams)
	if err != nil {
		t.Fatalf("marshal MachineServiceLogsParams: %v", err)
	}
	if string(raw) != `{"kind":"launchd","id":"com.example.worker","lines":200}` {
		t.Fatalf("MachineServiceLogsParams JSON = %s", raw)
	}
	var gotLogsParams MachineServiceLogsParams
	if err := json.Unmarshal(raw, &gotLogsParams); err != nil {
		t.Fatalf("unmarshal MachineServiceLogsParams: %v", err)
	}
	if gotLogsParams != logsParams {
		t.Fatalf("MachineServiceLogsParams round-trip = %#v, want %#v", gotLogsParams, logsParams)
	}

	logsResult := MachineServiceLogsResult{
		Kind:      ServiceKindDocker,
		ID:        "abcdef123456",
		Lines:     100,
		Truncated: true,
		Content:   "hello\n",
		Source:    "docker",
		Note:      "trimmed",
	}
	raw, err = json.Marshal(logsResult)
	if err != nil {
		t.Fatalf("marshal MachineServiceLogsResult: %v", err)
	}
	var gotLogsResult MachineServiceLogsResult
	if err := json.Unmarshal(raw, &gotLogsResult); err != nil {
		t.Fatalf("unmarshal MachineServiceLogsResult: %v", err)
	}
	if gotLogsResult != logsResult {
		t.Fatalf("MachineServiceLogsResult round-trip = %#v, want %#v", gotLogsResult, logsResult)
	}

	actionParams := MachineServiceActionParams{
		Kind:      ServiceKindSystemd,
		ID:        "redis.service",
		Action:    ServiceActionRestart,
		Confirmed: true,
	}
	raw, err = json.Marshal(actionParams)
	if err != nil {
		t.Fatalf("marshal MachineServiceActionParams: %v", err)
	}
	if string(raw) != `{"kind":"systemd","id":"redis.service","action":"restart","confirmed":true}` {
		t.Fatalf("MachineServiceActionParams JSON = %s", raw)
	}
	var gotActionParams MachineServiceActionParams
	if err := json.Unmarshal(raw, &gotActionParams); err != nil {
		t.Fatalf("unmarshal MachineServiceActionParams: %v", err)
	}
	if gotActionParams != actionParams {
		t.Fatalf("MachineServiceActionParams round-trip = %#v, want %#v", gotActionParams, actionParams)
	}

	actionResult := MachineServiceActionResult{
		Kind:   ServiceKindSystemd,
		ID:     "redis.service",
		Action: ServiceActionRestart,
		OK:     true,
		Output: "done",
	}
	raw, err = json.Marshal(actionResult)
	if err != nil {
		t.Fatalf("marshal MachineServiceActionResult: %v", err)
	}
	if string(raw) != `{"kind":"systemd","id":"redis.service","action":"restart","ok":true,"output":"done"}` {
		t.Fatalf("MachineServiceActionResult JSON = %s", raw)
	}
	var gotActionResult MachineServiceActionResult
	if err := json.Unmarshal(raw, &gotActionResult); err != nil {
		t.Fatalf("unmarshal MachineServiceActionResult: %v", err)
	}
	if gotActionResult != actionResult {
		t.Fatalf("MachineServiceActionResult round-trip = %#v, want %#v", gotActionResult, actionResult)
	}
}

func TestMachineServicesUnknownEnumLosslessRoundTrip(t *testing.T) {
	const itemInput = `{"kind":"podman","id":"ctr-1","name":"ctr-1","state":"degraded"}`
	var item MachineServiceItem
	if err := json.Unmarshal([]byte(itemInput), &item); err != nil {
		t.Fatalf("unmarshal unknown enum item: %v", err)
	}
	if item.Kind != ServiceKind("podman") || item.Kind.Valid() {
		t.Fatalf("item.Kind = %q (valid=%v), want raw \"podman\" with Valid()==false", item.Kind, item.Kind.Valid())
	}
	if item.State != ServiceState("degraded") || item.State.Valid() {
		t.Fatalf("item.State = %q (valid=%v), want raw \"degraded\" with Valid()==false", item.State, item.State.Valid())
	}
	reEncoded, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("remarshal unknown enum item: %v", err)
	}
	if string(reEncoded) != itemInput {
		t.Fatalf("unknown enum item round-trip JSON = %s, want %s", reEncoded, itemInput)
	}

	const mgrInput = `{"kind":"podman","available":true}`
	var mgr ServiceManagerStatus
	if err := json.Unmarshal([]byte(mgrInput), &mgr); err != nil {
		t.Fatalf("unmarshal unknown enum manager: %v", err)
	}
	if mgr.Kind != ServiceKind("podman") || mgr.Kind.Valid() {
		t.Fatalf("mgr.Kind = %q (valid=%v), want raw \"podman\" with Valid()==false", mgr.Kind, mgr.Kind.Valid())
	}
	reEncoded, err = json.Marshal(mgr)
	if err != nil {
		t.Fatalf("remarshal unknown enum manager: %v", err)
	}
	if string(reEncoded) != mgrInput {
		t.Fatalf("unknown enum manager round-trip JSON = %s, want %s", reEncoded, mgrInput)
	}

	const logsInput = `{"kind":"podman","id":"ctr-1"}`
	var logsParams MachineServiceLogsParams
	if err := json.Unmarshal([]byte(logsInput), &logsParams); err != nil {
		t.Fatalf("unmarshal unknown enum logs params: %v", err)
	}
	if logsParams.Kind != ServiceKind("podman") || logsParams.Kind.Valid() {
		t.Fatalf("logsParams.Kind = %q (valid=%v)", logsParams.Kind, logsParams.Kind.Valid())
	}
	reEncoded, err = json.Marshal(logsParams)
	if err != nil {
		t.Fatalf("remarshal unknown enum logs params: %v", err)
	}
	if string(reEncoded) != logsInput {
		t.Fatalf("unknown enum logs params round-trip JSON = %s, want %s", reEncoded, logsInput)
	}

	const actionInput = `{"kind":"podman","id":"ctr-1","action":"restart","confirmed":true}`
	var actionParams MachineServiceActionParams
	if err := json.Unmarshal([]byte(actionInput), &actionParams); err != nil {
		t.Fatalf("unmarshal unknown enum action params: %v", err)
	}
	if actionParams.Kind != ServiceKind("podman") || actionParams.Kind.Valid() {
		t.Fatalf("actionParams.Kind = %q (valid=%v)", actionParams.Kind, actionParams.Kind.Valid())
	}
	reEncoded, err = json.Marshal(actionParams)
	if err != nil {
		t.Fatalf("remarshal unknown enum action params: %v", err)
	}
	if string(reEncoded) != actionInput {
		t.Fatalf("unknown enum action params round-trip JSON = %s, want %s", reEncoded, actionInput)
	}
}

func TestMachineServicesZeroValueAndOmitEmpty(t *testing.T) {
	cases := []struct {
		name string
		val  any
		want string
	}{
		{
			name: "ServiceManagerStatus",
			val:  ServiceManagerStatus{},
			want: `{"kind":"","available":false}`,
		},
		{
			name: "MachineServiceItem",
			val:  MachineServiceItem{},
			want: `{"kind":"","id":"","name":"","state":""}`,
		},
		{
			name: "MachineServiceLogsParams",
			val:  MachineServiceLogsParams{},
			want: `{"kind":"","id":""}`,
		},
		{
			name: "MachineServiceLogsResult",
			val:  MachineServiceLogsResult{},
			want: `{"kind":"","id":"","lines":0,"content":""}`,
		},
		{
			name: "MachineServiceActionParams",
			val:  MachineServiceActionParams{},
			want: `{"kind":"","id":"","action":"","confirmed":false}`,
		},
		{
			name: "MachineServiceActionResult",
			val:  MachineServiceActionResult{},
			want: `{"kind":"","id":"","action":"","ok":false}`,
		},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(tc.val)
		if err != nil {
			t.Fatalf("marshal %s: %v", tc.name, err)
		}
		if string(raw) != tc.want {
			t.Errorf("%s zero JSON = %s, want %s", tc.name, raw, tc.want)
		}
	}
}

func TestValidateServiceID(t *testing.T) {
	valid := []struct {
		kind ServiceKind
		id   ServiceID
	}{
		{ServiceKindSystemd, "redis.service"},
		{ServiceKindSystemd, "worker@1.service"},
		{ServiceKindSystemd, "app:bg.timer"},
		{ServiceKindLaunchd, "com.example.worker"},
		{ServiceKindLaunchd, "homebrew.mxcl.postgresql_16"},
		{ServiceKindDocker, "a1b2c3d4e5f6"},
		{ServiceKindDocker, "my_app-web.1"},
	}
	for _, tc := range valid {
		if err := ValidateServiceID(tc.kind, tc.id); err != nil {
			t.Errorf("ValidateServiceID(%q, %q) = %v, want nil", tc.kind, tc.id, err)
		}
	}

	invalid := []struct {
		kind ServiceKind
		id   ServiceID
	}{
		{"", "redis.service"},
		{"unknown", "redis.service"},
		{ServiceKindSystemd, ""},
		{ServiceKindSystemd, "-u"},
		{ServiceKindSystemd, "--all"},
		{ServiceKindSystemd, "../etc/passwd"},
		{ServiceKindSystemd, "foo;rm -rf /"},
		{ServiceKindSystemd, "foo|cat"},
		{ServiceKindSystemd, "foo$(id)"},
		{ServiceKindSystemd, "foo bar.service"},
		{ServiceKindSystemd, "a/b.service"},
		{ServiceKindSystemd, ".hidden.service"},
		{ServiceKindLaunchd, "com.example@bad"},
		{ServiceKindLaunchd, "com.example:bad"},
		{ServiceKindDocker, "abc@def"},
		{ServiceKindDocker, "abc:def"},
		{ServiceKindDocker, ServiceID(strings.Repeat("a", 129))},
		{ServiceKindSystemd, ServiceID(strings.Repeat("a", 257))},
	}
	for _, tc := range invalid {
		if err := ValidateServiceID(tc.kind, tc.id); err == nil {
			t.Errorf("ValidateServiceID(%q, %q) = nil, want error", tc.kind, tc.id)
		}
	}
}

func TestValidateServiceActionAndClampLines(t *testing.T) {
	for _, a := range []string{ServiceActionStart, ServiceActionStop, ServiceActionRestart} {
		if err := ValidateServiceAction(a); err != nil {
			t.Errorf("ValidateServiceAction(%q) = %v", a, err)
		}
	}
	for _, a := range []string{"", "kill", "rm", "exec", "reload"} {
		if err := ValidateServiceAction(a); err == nil {
			t.Errorf("ValidateServiceAction(%q) = nil, want error", a)
		}
	}

	if got := ClampServiceLogLines(0); got != ServiceLogsDefaultLines {
		t.Errorf("ClampServiceLogLines(0) = %d, want %d", got, ServiceLogsDefaultLines)
	}
	if got := ClampServiceLogLines(-5); got != ServiceLogsDefaultLines {
		t.Errorf("ClampServiceLogLines(-5) = %d, want %d", got, ServiceLogsDefaultLines)
	}
	if got := ClampServiceLogLines(42); got != 42 {
		t.Errorf("ClampServiceLogLines(42) = %d, want 42", got)
	}
	if got := ClampServiceLogLines(9999); got != ServiceLogsMaxLines {
		t.Errorf("ClampServiceLogLines(9999) = %d, want %d", got, ServiceLogsMaxLines)
	}
}
