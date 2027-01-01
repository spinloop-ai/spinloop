package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/runtime"
)

func TestFactoryDeployInputStagesResolvedRuntimeOverrides(t *testing.T) {
	isolateConfig(t)
	project := filepath.Join(t.TempDir(), "not-created")
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, []byte("future-setting: keep-me\n")...)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := loadFactoryDeployInput(factoryDeployOptions{
		ConfigPath: configPath, ItemsPath: itemsPath, WorkflowsPath: workflowsPath,
		Bootstrap: true, Model: "org/flag", MaxIterations: 7, MaxTokens: 8192, TimeoutSeconds: 99,
	})
	if err != nil {
		t.Fatal(err)
	}
	if in.Config.Model != "org/flag" || in.Config.MaxIterations != 7 || in.Config.MaxTokens != 8192 || in.Config.TimeoutSeconds != 99 {
		t.Fatalf("resolved invocation contract = %+v", in.Config)
	}
	staged := filepath.Join(t.TempDir(), "factory.yaml")
	if err := writeFactorySanitizedYAMLWithConfig(configPath, staged, nil, &in.Config); err != nil {
		t.Fatal(err)
	}
	stagedData, err := os.ReadFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	text := string(stagedData)
	for _, want := range []string{"model: org/flag", "max-iterations: 7", "max-tokens: 8192", "timeout-seconds: 99", "future-setting: keep-me"} {
		if !strings.Contains(text, want) {
			t.Errorf("staged YAML missing %q:\n%s", want, text)
		}
	}
}

func TestFactoryDeployInputUsesRecordedDestinationFallbackBeforeValidation(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	writeBootstrapRuntimeRecord(t, project)
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	config := `dispatch: agentcore
dispatch-agentcore-project: ` + project + `
dispatch-agentcore-runtime: strands
state:
  store: dynamodb
  table: factory-state
  namespace: nightly
workspace:
  store: s3
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := loadFactoryDeployInput(factoryDeployOptions{
		ConfigPath: configPath, ItemsPath: itemsPath, WorkflowsPath: workflowsPath, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if in.RuntimeDeployment == nil {
		t.Fatal("recorded deployment was not retained for the hosted plan")
	}
	if in.Config.Model != "qwen3.6-27b" || in.Config.Workspace.Bucket != "factory-workspaces" || in.Config.State.LogsBucket != "factory-logs" {
		t.Fatalf("recorded fallback was not resolved: %+v", in.Config)
	}
	if in.Config.Workspace.Prefix != "workspaces" || in.Config.State.LogsPrefix != "logs" {
		t.Fatalf("recorded prefixes were not resolved: %+v", in.Config)
	}
	if _, err := runtime.ReadDeployment(project); err != nil {
		t.Fatal(err)
	}
}
