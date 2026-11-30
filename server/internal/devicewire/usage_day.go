package devicewire

// One day's token usage by machine and by model (docs/server/machines.md "One day by machine and model"): GET
// /api/v1/usage/day, hub feature usage_day. The manager sums the same rows as GET /api/v1/usage/days, so a day's
// total is the calendar's for that day.

// UsageDay is GET /api/v1/usage/day: one calendar day in the user's zone, every machine's tokens and each machine's
// and each model's part of them, largest first. It has no cost: the usage the nodes meter is the tokens read from
// the Agents' transcripts, and no amount of money a gateway or provider reported is stored with it.
type UsageDay struct {
	Date  string      `json:"date"` // 2006-01-02
	Zone  string      `json:"zone"`
	Total UsageTokens `json:"total"`
	// Machines: Key is the machine's id, Name its name ("" for a machine no longer here).
	Machines []UsagePart `json:"machines"`
	// Models: Key is the model as the Agent named it ("" when it named none); no Name (the apps name models).
	Models []UsagePart `json:"models"`
	// Stored: the manager keeps the history (Postgres); false: only what is in memory (the last 26 hours), so an
	// earlier day is empty.
	Stored bool `json:"stored"`
}

// UsageDayReply is GET /api/v1/usage/day's body.
type UsageDayReply struct {
	Usage UsageDay `json:"usage"`
}
