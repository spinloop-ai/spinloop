package factory

import (
	"strings"
	"testing"
)

func hostedConfig() FactoryConfig {
	return FactoryConfig{
		Dispatch: DispatchFargate,
		State: &StateConfig{
			Store: StateDynamoDB, Table: "factory-state", Namespace: "nightly", LogsBucket: "factory-logs",
		},
		Workspace: &WorkspaceConfig{Store: "s3", Bucket: "factory-workspaces"},
	}
}

func TestValidateHostedConfig_AcceptsTheHostedShape(t *testing.T) {
	if err := ValidateHostedConfig(hostedConfig()); err != nil {
		t.Fatalf("the hosted shape was refused: %v", err)
	}
}

func TestValidateHostedConfig_RefusesForegroundCombinationBeforeDeployment(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*FactoryConfig)
		want string
	}{
		{"file state", func(c *FactoryConfig) { c.State = nil }, "state.store: dynamodb"},
		{"local workspace", func(c *FactoryConfig) { c.Workspace = &WorkspaceConfig{} }, "workspace.store: s3"},
		{"missing workspace bucket", func(c *FactoryConfig) { c.Workspace.Bucket = "" }, "workspace.bucket"},
		{"docker dispatch", func(c *FactoryConfig) { c.Dispatch = "docker" }, "dispatch: fargate"},
		{"agentcore dispatch", func(c *FactoryConfig) { c.Dispatch = "agentcore" }, "dispatch: fargate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := hostedConfig()
			tc.edit(&cfg)
			err := ValidateHostedConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to name %q", err, tc.want)
			}
		})
	}
}

func TestCheckWorkspaceDispatch_FargateRequiresS3(t *testing.T) {
	cfg := FactoryConfig{Workspace: &WorkspaceConfig{}}
	if err := CheckWorkspaceDispatch(cfg, DispatchFargate); err == nil {
		t.Fatal("a local workspace was accepted for Fargate")
	}
}
