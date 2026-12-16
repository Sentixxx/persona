package sessiontree

import "time"

// SetProjectionClockForTest pins the clock the projection uses for the dormant grace window and returns a
// function that restores it. Tests in this package do not run in parallel.
func SetProjectionClockForTest(now time.Time) func() {
	prev := projectionNow
	projectionNow = func() time.Time { return now }
	return func() { projectionNow = prev }
}
