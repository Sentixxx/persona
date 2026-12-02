package prompts

// AgentEventPointer is the one line that ends the preview of an event Persona cut before it reached an Agent
// (assistant/agentevent.Spill): where the full text is.
type AgentEventPointer struct {
	Lang string // i18n code of the owner's language (en, zh-Hans, ja)
	ID   string // the event's id, for show_event
}

func RenderAgentEventPointer(p AgentEventPointer) string { return render("agents/event_pointer", p) }

// AgentEventBatchItem is one event of a batch: a compact header line (id, source, local time) and its text, already
// cut to a preview when it was long.
type AgentEventBatchItem struct {
	ID, Source, At string
	Text           string
}

// AgentEventBatch is the one message that carries the machine events held while an Agent was busy (docs/assistant/
// agent-work.md, "Agent event delivery"). More says further events wait for the next batch.
type AgentEventBatch struct {
	Lang   string
	Events []AgentEventBatchItem
	More   bool
}

func RenderAgentEventBatch(b AgentEventBatch) string { return render("agents/event_batch", b) }

// AgentStallNudge is the one message a stalled lead Agent gets before its owner is told (assistant/lead_stall.go).
type AgentStallNudge struct {
	Lang    string
	Minutes int
}

func RenderAgentStallNudge(n AgentStallNudge) string { return render("agents/stall_nudge", n) }
