package histguard

// TailCommitted is a source page's committed_to_seq (the end of its exported prefix; projected live steps follow it)
// on the logical numbering, or nil when the segment read does not cover the live tail. The live tail is the newest
// segment (last: first in backward order, last in forward order) while it is active (not frozen), read either as its
// newest backward page (inner 0) or forward from a cursor; a read capped by before_seq or through_seq (bounded) is not
// one. A missing or negative watermark is nil too. Readers that catch up forward need it as much as the newest page
// does: without it every step up to to_seq looks exported.
func TailCommitted(forward, bounded, last, frozen bool, inner, offset int, committed *int) *int {
	if frozen || bounded || !last || !forward && inner != 0 || committed == nil || *committed < 0 {
		return nil
	}
	projected := offset + *committed
	return &projected
}
