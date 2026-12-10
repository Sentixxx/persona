package prompts

// ProjectIssue carries the filed to-do and its hand-off instruction.
type ProjectIssue struct {
	Language, ID, Project, Title, Notes, Instruction string
	Criteria                                         []string
	Master                                           bool
}

// RenderProjectIssue renders the work brief for a Project Issue assignment.
func RenderProjectIssue(p ProjectIssue) string { return render("todo/project_issue", p) }
