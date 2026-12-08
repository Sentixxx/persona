package roleswire

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

func TestNodeIDConstructors(t *testing.T) {
	if got, want := RoleNodeID("  team-a ", "  lead "), nodegraphwire.NewNodeID(NodeKindRole, "team-a", "lead"); got != want {
		t.Fatalf("RoleNodeID = %+v, want %+v", got, want)
	}
	if got, want := OrgSpaceNodeID("  project ", "  alpha "), nodegraphwire.NewNodeID(NodeKindOrgSpace, "project", "alpha"); got != want {
		t.Fatalf("OrgSpaceNodeID = %+v, want %+v", got, want)
	}
}

func TestRoleNameValidation(t *testing.T) {
	for _, name := range []string{"lead", "agent-2", "ops.team", "v2_role"} {
		if got, err := ValidateRoleSlug(name); err != nil || got != name {
			t.Errorf("ValidateRoleSlug(%q) = %q, %v", name, got, err)
		}
		if got, err := ValidateScopeID(name); err != nil || string(got) != name {
			t.Errorf("ValidateScopeID(%q) = %q, %v", name, got, err)
		}
	}
	for _, name := range []string{"", "Upper", "has space", "bad:name", strings.Repeat("a", 65)} {
		if got, err := ValidateRoleSlug(name); err == nil || got != "" {
			t.Errorf("ValidateRoleSlug(%q) = %q, %v, want an error", name, got, err)
		}
		if got, err := ValidateScopeID(name); err == nil || got != "" {
			t.Errorf("ValidateScopeID(%q) = %q, %v, want an error", name, got, err)
		}
	}
}

func TestRoleRecordJSONRoundTrip(t *testing.T) {
	want := RoleRecord{
		ID: "project:alpha/lead",
		Spec: RoleSpec{
			ScopeKind: "project",
			ScopeID:   "alpha",
			Slug:      "lead",
			Name:      "Team lead",
			Residency: RoleResidencyResident,
			Status:    RoleStatusActive,
			LaunchSettings: &assistantwire.LeaderSettings{
				MachineID: "box",
				Cwd:       "/workspace",
			},
			Capabilities:  RoleCapabilities{CanSpawn: true, CanDelegate: true, MaxActiveChildren: 3},
			PolicyCeiling: &RolePolicyCeiling{MaxDepth: 2, MaxActiveChildren: 3, MaxTreeActive: 5},
		},
		BoundSessionKey: "box/session-1",
		BoundMachineID:  "box",
		BoundSessionID:  "session-1",
		RuntimeState:    "live",
		Revision:        4,
		CreatedAt:       time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		UpdatedAt:       time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got RoleRecord
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("JSON round trip = %#v, want %#v", got, want)
	}
}

func TestValidateRoleSpec(t *testing.T) {
	valid := RoleSpec{
		ScopeKind: "project",
		ScopeID:   "alpha",
		Slug:      "lead",
		Name:      "Team lead",
		Residency: RoleResidencyOnDemand,
		Status:    RoleStatusActive,
	}
	if err := ValidateRoleSpec(valid); err != nil {
		t.Fatalf("ValidateRoleSpec(valid) = %v", err)
	}

	invalid := valid
	invalid.Slug = "Lead Role"
	if err := ValidateRoleSpec(invalid); err == nil {
		t.Fatal("ValidateRoleSpec accepted an invalid slug")
	}
	invalid = valid
	invalid.ScopeKind = ""
	if err := ValidateRoleSpec(invalid); err == nil {
		t.Fatal("ValidateRoleSpec accepted an invalid scope kind")
	}
	invalid = valid
	invalid.Name = "  "
	if err := ValidateRoleSpec(invalid); err == nil {
		t.Fatal("ValidateRoleSpec accepted a blank role name")
	}
	invalid = valid
	invalid.Residency = "temporary"
	if err := ValidateRoleSpec(invalid); err == nil {
		t.Fatal("ValidateRoleSpec accepted an unknown residency")
	}
}
