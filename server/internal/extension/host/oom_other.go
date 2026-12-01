//go:build !linux

package host

// procRoot mirrors the Linux procfs test seam so cross-platform tests compile outside Linux.
var procRoot = "/proc"

// applyProcessOOMScoreAdj is a no-op outside Linux.
func applyProcessOOMScoreAdj(int, int) error { return nil }
