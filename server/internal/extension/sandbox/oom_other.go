//go:build !linux

package sandbox

// ApplySelfOOMScoreAdj reports ErrOOMUnsupported on non-Linux systems so callers degrade silently.
func ApplySelfOOMScoreAdj(score int) error {
	if ClampOOMScoreAdj(score) == 0 {
		return nil
	}
	return ErrOOMUnsupported
}
