package main

import (
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factory"
)

func TestRun_FactoryLambdaMarkerPrecedesGatewayAndCommandTree(t *testing.T) {
	isolateConfig(t)
	t.Setenv(factoryLambdaEnvVar, "1")
	t.Setenv(lambdaEnvVar, "1")
	t.Setenv(factory.TokenEnvVar, "factory-token")
	t.Setenv("SPINLOOP_FACTORY_CONFIG_DIR", t.TempDir())
	t.Setenv(factory.FargateSupervisorEnvVar, "")

	err := run([]string{})
	if err == nil {
		t.Fatal("the factory Lambda entrypoint should fail on its missing staged configuration")
	}
	if strings.Contains(err.Error(), "Usage:") || strings.Contains(err.Error(), "fleet.yaml") {
		t.Fatalf("the factory marker fell through to another runtime: %v", err)
	}
	if !strings.Contains(err.Error(), "factory.yaml") {
		t.Fatalf("the factory entrypoint did not name its staged configuration: %v", err)
	}
}

func TestRun_AgentcoreDispatcherMarkerPrecedesAPIAndCommandTree(t *testing.T) {
	isolateConfig(t)
	t.Setenv(factory.AgentcoreDispatcherEnvVar, "1")
	t.Setenv(factoryLambdaEnvVar, "1")
	t.Setenv(lambdaEnvVar, "1")
	t.Setenv(factory.FargateSupervisorEnvVar, "")
	t.Setenv("SPINLOOP_FACTORY_CONFIG_DIR", t.TempDir())

	err := run([]string{})
	if err == nil {
		t.Fatal("the AgentCore dispatcher entrypoint should fail on its missing staged configuration")
	}
	if strings.Contains(err.Error(), "Usage:") || !strings.Contains(err.Error(), "factory.yaml") {
		t.Fatalf("the dispatcher marker fell through to another runtime: %v", err)
	}
}

func TestRun_HostedRecoveryMarkerPrecedesAPIAndCommandTree(t *testing.T) {
	isolateConfig(t)
	t.Setenv(factory.HostedRecoveryLambdaEnvVar, "1")
	t.Setenv(factory.AgentcoreDispatcherEnvVar, "")
	t.Setenv(factory.FargateSupervisorEnvVar, "")
	t.Setenv(factoryLambdaEnvVar, "1")
	t.Setenv(lambdaEnvVar, "1")
	t.Setenv(factory.TokenEnvVar, "factory-token")
	t.Setenv("SPINLOOP_FACTORY_CONFIG_DIR", t.TempDir())

	err := run([]string{})
	if err == nil || !strings.Contains(err.Error(), "factory.yaml") {
		t.Fatalf("recovery marker fell through to another runtime: %v", err)
	}
	if strings.Contains(err.Error(), "Usage:") {
		t.Fatalf("recovery marker printed command help: %v", err)
	}
}

func TestRun_FargateSupervisorMarkerDoesNotStartCommandTree(t *testing.T) {
	isolateConfig(t)
	t.Setenv(factory.FargateSupervisorEnvVar, "1")
	t.Setenv(factory.FargateIntentEnvVar, "")
	t.Setenv("SPINLOOP_FARGATE_LAUNCH", "")
	t.Setenv(factoryLambdaEnvVar, "")
	t.Setenv(lambdaEnvVar, "")

	err := run([]string{})
	if err == nil || !strings.Contains(err.Error(), "SPINLOOP_FARGATE_LAUNCH") {
		t.Fatalf("the supervisor entrypoint should name its missing launch document, got %v", err)
	}
	if strings.Contains(err.Error(), "Usage:") {
		t.Fatalf("the supervisor marker printed command help: %v", err)
	}
}
