package node

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLauncherQuotaScopesUseConfiguredAccountInstances(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	rows := launcherQuotaScopes([]proto.Launcher{
		{Name: "claude-first", ConfigDir: first},
		{Name: "claude-same", ConfigDir: first},
		{Name: "claude-second", ConfigDir: second},
		{Name: "unknown"},
	})
	if rows[0].QuotaScope == "" || rows[0].QuotaScope != rows[1].QuotaScope ||
		rows[0].QuotaScope == rows[2].QuotaScope || rows[3].QuotaScope != "" {
		t.Fatalf("Claude accounts: %+v", rows)
	}
	aliases, _ := parseCodexAliases("one\x1fCODEX_HOME=" + first + "\x1fcodex\x1f\x1etwo\x1fCODEX_HOME=" + second + "\x1fcodex\x1f")
	if len(aliases) != 2 || aliases[0].QuotaScope != quotaProfileScope("codex", first) ||
		aliases[1].QuotaScope != quotaProfileScope("codex", second) || aliases[0].QuotaScope == aliases[1].QuotaScope {
		t.Fatalf("Codex accounts: %+v", aliases)
	}
	if runtimeQuotaScope("runtime-a", "same-launcher") == runtimeQuotaScope("runtime-b", "same-launcher") {
		t.Fatal("two registered runtime instances share a quota scope")
	}
}
