package prompts

// RoutinePrompt contains the owner's instructions for another routine in the same turn.
type RoutinePrompt struct {
	Title  string
	Prompt string
}

// MergedRoutines carries an already rendered primary prompt and its companion routines.
type MergedRoutines struct {
	Lang    string
	Primary string
	Members []RoutinePrompt
}

func RenderMergedRoutines(d MergedRoutines) string {
	return render("assistant/merged_routines", d)
}
