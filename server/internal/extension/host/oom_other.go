//go:build !linux

package host

// applyProcessOOMScoreAdj is a no-op outside Linux.
func applyProcessOOMScoreAdj(int, int) error { return nil }
