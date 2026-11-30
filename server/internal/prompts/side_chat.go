package prompts

// SideChat is the first message of a side chat (agents/side_chat, #19005, node/fork_side.go): the user's question
// behind a <persona-context kind="context"> block that tells the model it is a side conversation of another session
// of the user's. Every client draws the block as one collapsed context row beside the question, titled in Language.
type SideChat struct {
	Language string // the owner's interface language: "en", "zh-Hans" or "ja"; the block's title only
	Parent   string // the session it was opened from, by its title ("" when it has none)
	// Forked: the side is a native fork, so the session's conversation is already above the question; otherwise
	// Record is the read-only record of it (agents/engine_handoff with Side), or "" when none could be read.
	Forked  bool
	Record  string
	Message string // the user's question, as typed
}

// RenderSideChat is agents/side_chat.
func RenderSideChat(s SideChat) string { return render("agents/side_chat", s) }
