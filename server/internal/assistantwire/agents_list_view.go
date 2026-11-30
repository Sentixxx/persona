package assistantwire

// AgentsGrouping is how the Agents list groups its Agents, the word GET / PUT /api/v1/agents/display-settings carries
// (#18750): repo, space, todo, state, machine, app, recent or direction; "" while nobody chose one.
type AgentsGrouping string

// AgentsSort is how the Agents list orders its Agents (#18750): priority, updated or structural; "" while nobody chose
// one.
type AgentsSort string

// AgentsOrder is a sort with what the older sort_by_activity switch reads for it: display-settings saves and answers
// both, so a client that knows only the switch and one that knows the sort agree.
type AgentsOrder struct {
	Sort           AgentsSort `json:"sort"`
	SortByActivity bool       `json:"sort_by_activity"`
}

// AgentsRowStyle is how the Agents list draws a row (#18851): avatar, compact, cards or list (the iPhone's words); ""
// while nobody chose one.
type AgentsRowStyle string
