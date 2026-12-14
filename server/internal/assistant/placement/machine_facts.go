package placement

// ResolveWorkingCount picks the active working-agent count for headroom scoring while respecting
// extension privacy-space isolation.
func ResolveWorkingCount(summaryWorking *int, fleetWorking int, hasFleetWorking bool, claudeProcs *int, excludeSpaces bool) *int {
	var workingPtr *int
	switch {
	case excludeSpaces && summaryWorking != nil:
		w := *summaryWorking
		workingPtr = &w
	case !excludeSpaces:
		if hasFleetWorking {
			w := fleetWorking
			workingPtr = &w
		} else if summaryWorking != nil {
			w := *summaryWorking
			workingPtr = &w
		}
	}
	if !excludeSpaces && workingPtr == nil && claudeProcs != nil {
		w := max(*claudeProcs, 0)
		workingPtr = &w
	}
	return workingPtr
}
