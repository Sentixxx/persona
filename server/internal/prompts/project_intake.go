package prompts

// ProjectIntake asks a project's manager to take on the project's unclaimed Issues: judge each one's difficulty and
// hand it to an independent Agent. The manager only assesses and delegates.
type ProjectIntake struct {
	Language, ProjectID, Project string
	Issues                       []ProjectIntakeIssue
	// More is how many further unclaimed Issues wait for a later message.
	More int
}

// ProjectIntakeIssue is one unclaimed Issue; Notes is already shortened.
type ProjectIntakeIssue struct{ ID, Title, Notes string }

// RenderProjectIntake renders the intake request for a project manager.
func RenderProjectIntake(p ProjectIntake) string { return render("todo/project_intake", p) }
