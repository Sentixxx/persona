package larkcli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

func TestWindowsLookupFallbackUsesPowerShellApplication(t *testing.T) {
	pwsh, err := osproc.PowerShell("")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_PWSH", pwsh)
	t.Setenv("PATH", "")
	r := &Runner{cfg: Config{Bin: "pwsh.exe", Timeout: 5 * time.Second}}
	path, err := r.binary(t.Context())
	if err != nil || !filepath.IsAbs(path) || !strings.EqualFold(filepath.Base(path), "pwsh.exe") {
		t.Fatal(path, err)
	}
}
