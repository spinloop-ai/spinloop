package factory

import "fmt"

// ValidateHostedConfig checks the configuration a hosted factory can run.
// Hosting is deliberately a separate mode from the foreground command: the
// API and its supervisors need durable shared state and a remote container
// runtime, not the files and local processes of a foreground run.
func ValidateHostedConfig(hc FactoryConfig) error {
	if hc.State == nil || hc.State.StoreName() != StateDynamoDB {
		return fmt.Errorf("hosted factory deployment needs state.store: dynamodb with state.table and state.namespace")
	}
	if err := hc.State.Validate(); err != nil {
		return fmt.Errorf("hosted factory state: %v", err)
	}
	if hc.State.LogsBucket == "" {
		return fmt.Errorf("hosted factory deployment needs state.logs-bucket so retained logs have a stable name")
	}
	if hc.Workspace == nil || hc.Workspace.StoreName() != "s3" {
		return fmt.Errorf("hosted factory deployment needs workspace.store: s3 and workspace.bucket; the local workspace store is not reachable from hosted dispatch")
	}
	if err := hc.Workspace.Validate(); err != nil {
		return fmt.Errorf("hosted factory workspace: %v", err)
	}
	if hc.Dispatch != DispatchFargate && hc.Dispatch != DispatchAgentcore {
		return fmt.Errorf("hosted factory deployment needs dispatch: fargate or agentcore; bare and docker do not satisfy the hosted runtime contract")
	}
	return CheckWorkspaceDispatch(hc, hc.Dispatch)
}
