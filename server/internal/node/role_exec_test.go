package node

import (
	"slices"
	"testing"
)

func TestWorkspaceExecClass(t *testing.T) {
	for level, want := range map[string]string{
		"":                    "",
		"isolated_write":      "",
		"newer_level":         "",
		workspaceExecReadonly: workspaceExecReadonly,
		workspaceExecNone:     workspaceExecNone,
	} {
		if got := workspaceExecClass(level); got != want {
			t.Errorf("workspaceExecClass(%q) = %q, want %q", level, got, want)
		}
	}
}

func TestClipWorkspaceExecReplacesOnlyTheBuiltins(t *testing.T) {
	in := []string{"--mcp-config", `{"mcpServers":{"persona":{},"ext":{}}}`, "--allowedTools", "mcp__persona",
		"--tools", assistantBuiltinTools, "--disallowedTools", "Read(~/.ssh/**)"}
	for level, tools := range map[string]string{
		"":                    assistantBuiltinTools,
		"isolated_write":      assistantBuiltinTools,
		workspaceExecReadonly: workspaceReadonlyBuiltinTools,
		workspaceExecNone:     workspaceNoneBuiltinTools,
	} {
		got := clipWorkspaceExec(slices.Clone(in), level)
		want := slices.Clone(in)
		want[5] = tools
		if !slices.Equal(got, want) {
			t.Errorf("level %q: %q, want %q", level, got, want)
		}
	}
	if got := clipWorkspaceExec([]string{"--mcp-config", "{}"}, workspaceExecReadonly); !slices.Equal(got[2:], []string{"--tools", workspaceReadonlyBuiltinTools}) {
		t.Errorf("no --tools to replace: %q", got)
	}
}

func TestClipWorkspaceExecDoesNotEditCallerFlags(t *testing.T) {
	in := []string{"--tools", assistantBuiltinTools}
	_ = clipWorkspaceExec(in, workspaceExecNone)
	if in[1] != assistantBuiltinTools {
		t.Fatal("clipWorkspaceExec changed the caller's slice")
	}
}

func TestWorkspaceExecFingerprint(t *testing.T) {
	n := &Node{}
	base := n.executionFingerprint("", modelExecution{Model: "m"})
	for _, level := range []string{"isolated_write", "newer_level"} {
		if got := n.executionFingerprint("", modelExecution{Model: "m", WorkspaceExec: level}); got != base {
			t.Errorf("%s changed the fingerprint: an unclipped role must not restart its process", level)
		}
	}
	ro := n.executionFingerprint("", modelExecution{Model: "m", WorkspaceExec: workspaceExecReadonly})
	none := n.executionFingerprint("", modelExecution{Model: "m", WorkspaceExec: workspaceExecNone})
	if ro == base || none == base || ro == none {
		t.Error("a clipped level must change the fingerprint, or the warm spare's full tool list is reused")
	}
}

func TestClipWorkspaceExecNeverWidensARoundsTools(t *testing.T) {
	got := clipWorkspaceExec([]string{"--tools", roundBuiltinTools, "--strict-mcp-config"}, workspaceExecReadonly)
	if !slices.Equal(got, []string{"--tools", "Read,Skill,ToolSearch", "--strict-mcp-config"}) {
		t.Fatalf("round under readonly = %q", got)
	}
}

func TestWorkspaceExecNarrower(t *testing.T) {
	for _, row := range []struct {
		level, than string
		want        bool
	}{
		{workspaceExecNone, "", true},
		{workspaceExecReadonly, "", true},
		{workspaceExecNone, workspaceExecReadonly, true},
		{"", workspaceExecReadonly, false},
		{"isolated_write", "", false},
		{workspaceExecReadonly, workspaceExecReadonly, false},
	} {
		if got := workspaceExecNarrower(row.level, row.than); got != row.want {
			t.Errorf("workspaceExecNarrower(%q, %q) = %t", row.level, row.than, got)
		}
	}
}

// A held fallback picks the model, never the message's authorization: a level narrowed after the hold still applies.
func TestWorkspaceExecSurvivesAFallbackHold(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := assistantNode(t)
	n.mu.Lock()
	n.holdFallback(id, "claude", modelExecution{Model: "primary-model", Fingerprint: "fp"}, modelExecution{Model: "fallback-model", Fingerprint: "fp"})
	n.mu.Unlock()
	got := n.heldFallback(id, "claude", modelExecution{Model: "primary-model", Fingerprint: "fp", WorkspaceExec: workspaceExecReadonly})
	if got.Model != "fallback-model" || got.WorkspaceExec != workspaceExecReadonly {
		t.Fatalf("held execution = %+v, want the fallback model at readonly", got)
	}
}
