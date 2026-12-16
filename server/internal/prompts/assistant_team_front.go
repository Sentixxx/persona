package prompts

// Team mode's front conversation (docs/assistant/team-mode.md): a pure-API conversation with no tools that answers the
// owner and routes work to the execution layer through a trailing <persona-control> block. Every template takes the
// owner's Language ("zh-Hans", "ja", anything else English).

// TeamFront is the front's system prompt with its state snapshot.
type TeamFront struct {
	Language string
	// NewRoutes: a harness policy is on, so routes other than main and project:<id> open new execution conversations.
	NewRoutes bool
	Projects  []TeamFrontProject
	Routes    []TeamFrontRoute
	Open      []TeamFrontDirective
	Todos     []TeamFrontTodo
	Summary   string // the rolling summary of older messages; data, never instructions
}

// TeamFrontProject is a project the front may delegate to as project:<ID>.
type TeamFrontProject struct{ ID, Title string }

// TeamFrontRoute is an execution route's state and the first line of its latest report.
type TeamFrontRoute struct{ Key, State, Last string }

// TeamFrontDirective is a directive still in progress.
type TeamFrontDirective struct{ Route, State, Brief string }

// TeamFrontTodo is an open to-do the main execution conversation supervises.
type TeamFrontTodo struct{ Title, State string }

// RenderTeamFront is the front's system prompt.
func RenderTeamFront(d TeamFront) string { return render("assistant/team_front", d) }

// TeamFrontReport is one execution report as the front reads it in its conversation.
type TeamFrontReport struct {
	Language, Route, Status, Text string
	Links                         []string
	Cut                           bool // the reply was shortened
}

// RenderTeamFrontReport is an execution report as a message to the front.
func RenderTeamFrontReport(d TeamFrontReport) string { return render("assistant/team_front_report", d) }

// TeamFrontAnswer is the owner's answer to a question the front asked.
type TeamFrontAnswer struct{ Language, Question, Answer string }

// RenderTeamFrontAnswer is the owner's answer as a message to the front.
func RenderTeamFrontAnswer(d TeamFrontAnswer) string { return render("assistant/team_front_answer", d) }

// TeamFrontFix asks the front to correct an invalid directive block.
type TeamFrontFix struct {
	Language string
	Problems []string
}

// RenderTeamFrontFix is the correction request after an invalid directive block.
func RenderTeamFrontFix(d TeamFrontFix) string { return render("assistant/team_front_fix", d) }

// TeamDelegate is a directive's work as its execution conversation receives it.
type TeamDelegate struct {
	Language, Brief, Intent, TodoID string
	Workspace                       string // a new execution conversation's workspace, as the harness policy chose
	Readonly                        bool
}

// RenderTeamDelegate is the message that hands a directive's work to an execution conversation.
func RenderTeamDelegate(d TeamDelegate) string { return render("assistant/team_delegate", d) }

// TeamFrontSummary folds older front messages into its rolling summary.
type TeamFrontSummary struct {
	Language, Previous string
	Lines              []TeamFrontLine
}

// TeamFrontLine is one older message: who said it (owner, Persona, report, answer) and its words.
type TeamFrontLine struct{ Who, Text string }

// RenderTeamFrontSummary is the request that folds older messages into the front's summary.
func RenderTeamFrontSummary(d TeamFrontSummary) string {
	return render("assistant/team_front_summary", d)
}
