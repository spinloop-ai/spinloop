package main

import (
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factory"
)

func TestFactoryFargateConfigRequiresRuntimePrerequisites(t *testing.T) {
	t.Setenv("SPINLOOP_FACTORY_CLUSTER", "")
	t.Setenv("SPINLOOP_FACTORY_TASK_DEFINITION", "factory-task")
	t.Setenv("SPINLOOP_FACTORY_SUBNETS", "subnet-a")
	_, err := factoryFargateConfig(factory.FactoryConfig{})
	if err == nil || !strings.Contains(err.Error(), "SPINLOOP_FACTORY_CLUSTER") {
		t.Fatalf("missing cluster should be named, got %v", err)
	}
}

func TestFactoryFargateConfigResolvesTaskAndDurableLogs(t *testing.T) {
	t.Setenv("SPINLOOP_FACTORY_CLUSTER", "factory-cluster")
	t.Setenv("SPINLOOP_FACTORY_TASK_DEFINITION", "factory-task")
	t.Setenv("SPINLOOP_FACTORY_SUBNETS", "subnet-a, subnet-b")
	t.Setenv("SPINLOOP_FACTORY_SECURITY_GROUPS", "sg-a")
	t.Setenv("SPINLOOP_FACTORY_ASSIGN_PUBLIC_IP", "true")
	t.Setenv("SPINLOOP_FACTORY_LOG_BUCKET", "")
	t.Setenv("SPINLOOP_FACTORY_LOG_PREFIX", "")
	cfg, err := factoryFargateConfig(factory.FactoryConfig{State: &factory.StateConfig{
		Store: factory.StateDynamoDB, LogsBucket: "factory-logs", LogsPrefix: "factory",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cluster != "factory-cluster" || cfg.TaskDefinition != "factory-task" || cfg.ContainerName != "supervisor" {
		t.Errorf("unexpected task config: %+v", cfg)
	}
	if len(cfg.Subnets) != 2 || cfg.Subnets[1] != "subnet-b" || !cfg.AssignPublicIP {
		t.Errorf("network config was not resolved: %+v", cfg)
	}
	if cfg.LogBucket != "factory-logs" || cfg.LogPrefix != "factory" {
		t.Errorf("log destination was not resolved: %+v", cfg)
	}
}
