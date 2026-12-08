package projectshost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func TestProjectsSwitch(t *testing.T) {
	if InBuild() || Enabled(nil) {
		t.Fatal("Projects is available without a provider")
	}
	unprovided := port
	t.Cleanup(func() { port = unprovided })
	port = moduleswitch.NewPort[func() bool]("projectshost")
	available := true
	Provide(ModuleID, func() bool { return available })
	if !InBuild() || !Enabled(nil) || !Enabled([]string{"roles"}) {
		t.Fatal("the Projects provider should be available with Projects on, even when Roles is off")
	}
	if Enabled([]string{ModuleID}) {
		t.Fatal("Projects is available with its switch off")
	}
	available = false
	if !InBuild() || Enabled(nil) {
		t.Fatal("a disabled provider should be linked but unavailable")
	}
}
