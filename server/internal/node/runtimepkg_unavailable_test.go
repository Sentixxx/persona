package node

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

func TestMissingBridgePackagesStopSupervisors(t *testing.T) {
	t.Setenv(runtimepkg.OverrideEnv, t.TempDir())
	t.Setenv("PERSONA_BUILTIN_OPENCODE", "1")
	oldFind := findOpencodeExecutable
	findOpencodeExecutable = func() string { return "opencode" }
	t.Cleanup(func() { findOpencodeExecutable = oldFind })

	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		host := NewRuntimeHost("test", filepath.Join(dir, "runtime.sock"))
		logs := &lockedLog{}
		host.logger = log.New(logs, "", 0)
		if _, err := paseoBridgeCommand(context.Background(), host); !errors.Is(err, errRuntimePackageUnavailable) {
			t.Fatalf("Paseo missing package: %v", err)
		}
		if _, err := opencodeBridgeCommand(context.Background(), host, "opencode", "test"); !errors.Is(err, errRuntimePackageUnavailable) {
			t.Fatalf("opencode missing package: %v", err)
		}
		host.setPaseoBridge(true)
		defer host.setPaseoBridge(false)
		host.setOpencodeBridge(true)
		defer host.setOpencodeBridge(false)
		synctest.Wait()
		for name, done := range map[string]<-chan struct{}{"Paseo": host.paseo.done, "opencode": host.opencode.done} {
			select {
			case <-done:
			default:
				t.Errorf("%s supervisor kept retrying a missing package", name)
			}
		}
		if note := host.paseoBridgeNote(); !strings.Contains(note, "unavailable in this build") {
			t.Errorf("Paseo status: %s", note)
		}
		if got := logs.String(); strings.Count(got, "unavailable in this build") != 2 || strings.Contains(got, "again in") {
			t.Errorf("want one unavailable notice per supervisor: %s", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "runtime-packages")); !os.IsNotExist(err) {
			t.Errorf("missing packages were written out: %v", err)
		}
	})
}

func TestMissingRuntimePackagesAreNotOfferedOrServed(t *testing.T) {
	t.Setenv(runtimepkg.OverrideEnv, "")
	host := NewRuntimeHost("test", "runtime.sock")
	logs := &lockedLog{}
	host.logger = log.New(logs, "", 0)
	for _, name := range []string{"persona-dsh-runtime", "persona-pi-runtime", opencodePackage, paseoPackage,
		"jarvis-dsh-runtime", "jarvis-pi-runtime", "jarvis-paseo-runtime"} {
		for range 3 { // Reconnects and repeated fetches must not repeat the notice.
			var hello runtimeHello
			if err := json.Unmarshal([]byte(`{"runtime":"external","package":{"name":"`+name+`","hash":"old"}}`), &hello); err != nil {
				t.Fatal(err)
			}
			h := &runtimeConn{hello: hello}
			if offer := host.packageOffer(h, hello); offer != nil {
				t.Errorf("offered omitted package %s: %v", name, offer)
			}
			params, _ := json.Marshal(map[string]string{"name": name})
			_, err := host.servePackage(h, params)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != "not_found" || !strings.Contains(re.Message, "unavailable in this build") {
				t.Errorf("fetch %s: %v", name, err)
			}
			// The same refusal applies to a connection granted only package-update access.
			h = &runtimeConn{updateOnly: true, updatePackage: name, updateRuntime: "external"}
			if _, err := host.servePackage(h, params); !errors.As(err, &re) || re.Code != "not_found" {
				t.Errorf("update-only fetch %s: %v", name, err)
			}
		}
	}
	if got := logs.String(); strings.Count(got, "unavailable in this build") != 4 {
		t.Errorf("want one notice per canonical package across reconnects and legacy aliases: %s", got)
	}
}
