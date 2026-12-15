package supervisequeue

import (
	"testing"
	"time"
)

func TestPromptHoldWaitsForItsOwnLine(t *testing.T) {
	var prompts PromptHold
	asked := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	submitted := asked.Add(time.Second)
	expires := submitted.Add(time.Minute)
	first := prompts.Hold("todo_a", submitted, expires)
	if !prompts.Holds("todo_a", asked, submitted) || prompts.Holds("todo_b", asked, submitted) ||
		prompts.Holds("todo_a", submitted, submitted) || prompts.Holds("todo_a", asked, expires) {
		t.Fatal("a held prompt must guard only its own task and round until its deadline")
	}
	second := prompts.Hold("todo_a", submitted, expires)
	first()
	first()
	if !prompts.Holds("todo_a", asked, submitted) {
		t.Fatal("releasing the first prompt also released a second prompt")
	}
	second()
	if prompts.Holds("todo_a", asked, submitted) {
		t.Fatal("a settled prompt still holds the default")
	}
}
