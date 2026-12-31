package factory

// withWorkflowDefault returns an effective dispatch copy. It never changes
// the authored item: an explicit workflow always wins, and an empty default
// leaves the item exactly as it was.
func withWorkflowDefault(item Item, defaultWorkflow string) Item {
	if item.Workflow == "" && defaultWorkflow != "" {
		item.Workflow = defaultWorkflow
	}
	return item
}
