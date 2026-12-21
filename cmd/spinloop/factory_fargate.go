package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/factory"
)

// factoryFargateConfig resolves the deployed ECS runtime for the explicit
// fargate backend. The CDK stack supplies these as function/task environment;
// an operator running the same backend outside that stack supplies the same
// variables. No local Docker daemon is involved.
func factoryFargateConfig(hc factory.FactoryConfig) (factory.FargateConfig, error) {
	cfg := factory.FargateConfig{
		Cluster:        os.Getenv("SPINLOOP_FACTORY_CLUSTER"),
		TaskDefinition: os.Getenv("SPINLOOP_FACTORY_TASK_DEFINITION"),
		ContainerName:  os.Getenv("SPINLOOP_FACTORY_CONTAINER_NAME"),
		Region:         os.Getenv("SPINLOOP_FACTORY_REGION"),
		Subnets:        factoryEnvList("SPINLOOP_FACTORY_SUBNETS"),
		SecurityGroups: factoryEnvList("SPINLOOP_FACTORY_SECURITY_GROUPS"),
		Gateway:        os.Getenv("SPINLOOP_FACTORY_GATEWAY"),
		LogGroup:       os.Getenv("SPINLOOP_FACTORY_LOG_GROUP"),
		LogBucket:      os.Getenv("SPINLOOP_FACTORY_LOG_BUCKET"),
		LogPrefix:      os.Getenv("SPINLOOP_FACTORY_LOG_PREFIX"),
	}
	if cfg.ContainerName == "" {
		cfg.ContainerName = "supervisor"
	}
	if value := os.Getenv("SPINLOOP_FACTORY_ASSIGN_PUBLIC_IP"); value != "" {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return factory.FargateConfig{}, fmt.Errorf("SPINLOOP_FACTORY_ASSIGN_PUBLIC_IP must be a boolean, got %q", value)
		}
		cfg.AssignPublicIP = parsed
	}
	if hc.State != nil {
		if cfg.LogBucket == "" {
			cfg.LogBucket = hc.State.LogsBucket
		}
		if cfg.LogPrefix == "" {
			cfg.LogPrefix = hc.State.LogPrefix()
		}
	}
	for name, value := range map[string]string{
		"SPINLOOP_FACTORY_CLUSTER":         cfg.Cluster,
		"SPINLOOP_FACTORY_TASK_DEFINITION": cfg.TaskDefinition,
		"SPINLOOP_FACTORY_SUBNETS":         strings.Join(cfg.Subnets, ","),
	} {
		if value == "" {
			return factory.FargateConfig{}, fmt.Errorf("the fargate backend needs %s: set it in the task environment or factory runtime configuration", name)
		}
	}
	return cfg, nil
}

func factoryEnvList(name string) []string {
	var out []string
	for _, value := range strings.Split(os.Getenv(name), ",") {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}
