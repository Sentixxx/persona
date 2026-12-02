//go:build !windows

package nodekit

import "path/filepath"

// ProgName returns a command line's program base name for agent matching.
func ProgName(argv0 string) string { return filepath.Base(argv0) }
