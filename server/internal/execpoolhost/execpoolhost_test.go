package execpoolhost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func TestPortUnprovidedByDefault(t *testing.T) {
	if InBuild(moduleswitch.Set{}) {
		t.Fatal("port should not be provided without composition root")
	}
	if l, ok := New(moduleswitch.Set{}, nil); ok || l != nil {
		t.Fatalf("New = (%v, %v), want (nil, false)", l, ok)
	}
	if InBuild(moduleswitch.Off(ModuleID)) {
		t.Fatal("port should be off when ModuleID is switched off")
	}
}
