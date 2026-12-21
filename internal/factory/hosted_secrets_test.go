package factory

import (
	"context"
	"os"
	"testing"
)

func TestHostedSecretReferencesLoadValues(t *testing.T) {
	old := hostedSecretValue
	t.Cleanup(func() { hostedSecretValue = old })
	hostedSecretValue = func(_ context.Context, arn string) (string, error) {
		if arn == "api-arn" {
			return "api-secret", nil
		}
		return `{"GH_TOKEN":"gh-secret","SPINLOOP_FACTORY_GATEWAY_TOKEN":"gateway-secret"}`, nil
	}
	t.Setenv(HostedAPISecretARNEnv, "api-arn")
	token, err := hostedAPITokenFromSecret()
	if err != nil || token != "api-secret" {
		t.Fatalf("API secret token = %q, %v", token, err)
	}
	t.Setenv(HostedRuntimeSecretARNEnv, "runtime-arn")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("SPINLOOP_FACTORY_GATEWAY_TOKEN", "")
	if err := loadHostedRuntimeEnvironment(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("GH_TOKEN"); got != "gh-secret" {
		t.Fatalf("runtime GH_TOKEN = %q", got)
	}
	if got := os.Getenv("SPINLOOP_FACTORY_GATEWAY_TOKEN"); got != "gateway-secret" {
		t.Fatalf("runtime gateway token = %q", got)
	}
}
