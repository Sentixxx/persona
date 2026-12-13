package voice

import "testing"

func TestWindowsKeyCommandUsesPowerShell(t *testing.T) {
	provider := voiceProvider{ID: "fixture", KeyCommand: `[Console]::Out.WriteLine('synthetic-fixture')`}
	got, err := provider.credential(t.Context())
	if err != nil || got != "synthetic-fixture" {
		t.Fatal("PowerShell credential fixture failed", err)
	}
}
