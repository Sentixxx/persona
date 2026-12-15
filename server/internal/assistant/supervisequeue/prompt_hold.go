package supervisequeue

import (
	"sync"
	"time"
)

type PromptHold struct {
	mu    sync.Mutex
	waits map[*heldPrompt]struct{}
}

type heldPrompt struct {
	todo    string
	at      time.Time
	expires time.Time
}

func (hold *PromptHold) Hold(todo string, at, expires time.Time) func() {
	prompt := &heldPrompt{todo: todo, at: at, expires: expires}
	hold.mu.Lock()
	if hold.waits == nil {
		hold.waits = make(map[*heldPrompt]struct{})
	}
	hold.waits[prompt] = struct{}{}
	hold.mu.Unlock()
	return func() {
		hold.mu.Lock()
		delete(hold.waits, prompt)
		hold.mu.Unlock()
	}
}

func (hold *PromptHold) Holds(todo string, asked, now time.Time) bool {
	hold.mu.Lock()
	defer hold.mu.Unlock()
	for prompt := range hold.waits {
		if prompt.todo == todo && prompt.at.After(asked) && now.Before(prompt.expires) {
			return true
		}
	}
	return false
}
