package prompts

// ProjectIntake asks a project's manager to take on the project's unclaimed Issues: file each under a direction
// (stream), judge its difficulty and hand it to an independent Agent. The manager only assesses and delegates.
type ProjectIntake struct {
	Language, ProjectID, Project string
	Issues                       []ProjectIntakeIssue
	Streams                      []ProjectIntakeStream
	// More is how many further unclaimed Issues wait for a later message.
	More int
}

// ProjectIntakeIssue is one unclaimed Issue; Notes is already shortened.
type ProjectIntakeIssue struct{ ID, Title, Notes string }

// ProjectIntakeStream is one active direction of the project.
type ProjectIntakeStream struct{ ID, Name, Description string }

// RenderProjectIntake renders the intake request for a project manager.
func RenderProjectIntake(p ProjectIntake) string { return render("todo/project_intake", p) }
