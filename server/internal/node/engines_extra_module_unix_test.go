//go:build linux || darwin

package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestTakeoverScreenHostTernDisabledReturnsNil verifies that codex takeover safely falls back (returns nil) when
// engines-extra is switched off or omitted from the build.
func TestTakeoverScreenHostTernDisabledReturnsNil(t *testing.T) {
	prevHub := hubModules.Load()
	t.Cleanup(func() { hubModules.Store(prevHub) })
	setHubModules([]string{moduleswitch.Marker})

	n, _ := testNode(t)
	if h := n.takeoverScreenHost(host.Tern); h != nil {
		t.Fatalf("takeoverScreenHost(host.Tern) with engines-extra off = %v, want nil", h)
	}
}
