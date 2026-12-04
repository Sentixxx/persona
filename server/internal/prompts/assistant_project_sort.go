package prompts

// ProjectSort carries the owner's language and the response shape for one sort request.
type ProjectSort struct {
	Language string
	Batch    bool
}

func RenderProjectSort(p ProjectSort) string {
	return render("assistant/project_sort", p)
}
