package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

func installLocalArchive(t *testing.T, reg *extension.Registry, dir string) *extension.Extension {
	t.Helper()
	ctx := context.Background()
	archive := filepath.Join(t.TempDir(), "pkg.tar.gz")
	if err := os.WriteFile(archive, tarDir(t, dir), 0o600); err != nil {
		t.Fatal(err)
	}
	pv, err := reg.Preview(ctx, "file:"+archive, "")
	if err != nil {
		t.Fatal(err)
	}
	p, err := reg.Install(ctx, pv.ID, pv.Digest, "cli")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExtensionCommandUpgradeMarketSameVersionRebind(t *testing.T) {
	ctx := context.Background()
	h, phone, _ := marketDevices(t)
	mux := h.routes()
	mk := newUpgradeMarket(t)
	h.extensions.markets.client = mk.srv.Client()
	dir := uiPackage(t)
	mk.publish(dir)

	code, out := call(t, mux, "POST", "/api/v1/extensions/-/markets", phone, fmt.Sprintf(`{"spec": %q}`, mk.srv.URL+"/plugins/"))
	if code != 200 {
		t.Fatalf("add market failed: %d %v", code, out)
	}
	mid := out["id"].(string)
	installLocalArchive(t, h.extensions.reg, dir)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_LISTEN", "")
	cfgBytes, _ := json.Marshal(map[string]any{"listen": ln.Addr().String(), "token": h.cfg.Token})
	if err := os.WriteFile(filepath.Join(home, "hub.json"), cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if err := ExtensionCommand(ctx, []string{"upgrade", "other-ext", "market:" + mid + "/example-ui", "--yes"}, strings.NewReader(""), &stdout, &stderr); err == nil {
		t.Fatal("expected CLI upgrade with mismatched extension ID to fail")
	}
	if got := h.extensions.reg.Get("example-ui").Record.Origin; extension.FromMarket(got) != "" {
		t.Fatalf("mismatched CLI upgrade mutated origin to %q", got)
	}

	stdout.Reset()
	stderr.Reset()
	if err := ExtensionCommand(ctx, []string{"upgrade", "example-ui", "market:" + mid + "/example-ui", "--yes"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("CLI same-version market upgrade failed: %v\n%s\n%s", err, stdout.String(), stderr.String())
	}
	p := h.extensions.reg.Get("example-ui")
	if p.Record.Origin != "market:"+mid+"/example-ui" || p.Record.Version != "1.0.0" {
		t.Fatalf("unexpected record after CLI rebind: origin=%q version=%q", p.Record.Origin, p.Record.Version)
	}
}
