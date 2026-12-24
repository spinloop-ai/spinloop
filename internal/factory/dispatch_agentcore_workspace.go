package factory

// The custom Runtime V2 agent owns its S3 workspace tools. These names are
// retained as small prompt helpers for embedders that want to tell the agent
// which item workspace it is working in; no InvokeAgentRuntimeCommand session
// bracket is used by the factory launcher.
const sessionWorkspaceRoot = "/workspace"

func sessionWorkspaceDir(itemID string) string {
	return sessionWorkspaceRoot + "/" + itemID
}

func sessionWorkspaceNote(dir string) string {
	return "Work in the directory " + dir + ": use the runtime's workspace tools for this item's files."
}
