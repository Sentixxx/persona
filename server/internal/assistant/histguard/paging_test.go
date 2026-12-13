package histguard

import (
	"testing"
)

func TestTailCommittedCoversBothDirectionsOfTheLiveTail(t *testing.T) {
	five, zero, negative := 5, 0, -1
	type read struct {
		forward, bounded, last, frozen bool
		inner                          int
	}
	tail, forwardTail := read{last: true}, read{forward: true, last: true}
	cases := []struct {
		name      string
		read      read
		committed *int
		want      int // -1: nil
	}{
		{"newest backward page", tail, &five, 11},
		{"forward catch-up reaching the tail", forwardTail, &five, 11},
		{"forward catch-up ignores the backward page index", read{forward: true, last: true, inner: 3}, &five, 11},
		{"zero watermark is a real one", forwardTail, &zero, 6},
		{"older backward page of the tail", read{last: true, inner: 1}, &five, -1},
		{"backward page capped by before_seq", read{last: true, bounded: true}, &five, -1},
		{"forward through_seq range", read{forward: true, last: true, bounded: true}, &five, -1},
		{"forward read of an older segment", read{forward: true}, &five, -1},
		{"backward read of an older segment", read{}, &five, -1},
		{"frozen newest segment", read{forward: true, last: true, frozen: true}, &five, -1},
		{"source without a watermark", forwardTail, nil, -1},
		{"negative watermark", forwardTail, &negative, -1},
	}
	for _, c := range cases {
		r := c.read
		got := TailCommitted(r.forward, r.bounded, r.last, r.frozen, r.inner, 6, c.committed)
		if c.want < 0 {
			if got != nil {
				t.Errorf("%s: committed = %d, want nil", c.name, *got)
			}
			continue
		}
		if got == nil || *got != c.want {
			t.Errorf("%s: committed = %v, want %d", c.name, got, c.want)
		}
	}
}
