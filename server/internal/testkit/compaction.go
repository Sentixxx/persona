package testkit

import (
	"github.com/nwverse/persona/server/internal/proto"
	"sync"
	"time"
)

// ControlledClock returns a synchronized test clock, its advance function and current value.
func ControlledClock(start time.Time) (func() time.Time, func(time.Duration), *time.Time) {
	now := start
	var mu sync.Mutex
	read := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	return read, advance, &now
}

// MainCompactStepItems builds alternating prompt/reply steps for compaction probes.
func MainCompactStepItems(fromSeq, toSeq int, ts time.Time) []proto.Item {
	if toSeq < fromSeq {
		return nil
	}
	items := make([]proto.Item, 0, toSeq-fromSeq+1)
	for seq := fromSeq; seq <= toSeq; seq++ {
		role := "assistant"
		if seq%2 == 1 {
			role = "user"
		}
		items = append(items, proto.Item{
			Seq:  seq,
			TS:   ts,
			Role: role,
			Kind: proto.KindText,
			Text: "step",
		})
	}
	return items
}
