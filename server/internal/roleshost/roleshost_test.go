package roleshost

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/roleswire"
)

type testHost struct{ Host }
type testLayer struct{ Layer }

func TestProvide(t *testing.T) {
	saved := port
	t.Cleanup(func() { port = saved })
	port = moduleswitch.NewPort[func(Host) Layer]("roleshosttest")
	host, layer := &testHost{}, &testLayer{}
	if InBuild() || New(host, nil) != nil {
		t.Fatal("the roles layer is present without a provider")
	}

	builds := 0
	Provide(ModuleID, func(got Host) Layer {
		builds++
		if got != host {
			t.Fatal("the constructor received the wrong host")
		}
		return layer
	})
	if !InBuild() || New(host, []string{"another-module"}) != layer || builds != 1 {
		t.Fatalf("the enabled roles provider ran %d times", builds)
	}
	if New(host, []string{ModuleID}) != nil || !InBuild() || builds != 1 {
		t.Fatalf("the disabled roles provider ran, builds = %d", builds)
	}
}

func TestRoleRoutesRelayed(t *testing.T) {
	want := []string{
		roleswire.RouteRoleList, roleswire.RouteRoleCreate, roleswire.RouteRoleGet, roleswire.RouteRoleUpdate,
		roleswire.RouteRoleDelete, roleswire.RouteRoleOpen, roleswire.RouteRoleMessage, roleswire.RouteRoleTopology,
	}
	var got []string
	for _, pattern := range assistantwire.Routes {
		_, path, _ := strings.Cut(pattern, " ")
		if path == "/api/v1/roles" || strings.HasPrefix(path, "/api/v1/roles/") {
			got = append(got, pattern)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("role routes relayed by the hub = %v, want %v", got, want)
	}
}
