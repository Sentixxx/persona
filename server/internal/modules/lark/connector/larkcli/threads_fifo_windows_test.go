//go:build windows

package larkcli

import "testing"

func requirePOSIXThreadTest(t *testing.T) {
	t.Skip("POSIX shell scripts and FIFOs")
}

func makeThreadTestFIFO(path string) error { return nil }
