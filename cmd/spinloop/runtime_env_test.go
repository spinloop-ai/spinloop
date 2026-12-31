package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/fleet"
)

const runtimeSubprocessHelperStatus = `{"projectName":"p","target":"default","region":"us-east-1","resources":[{"resourceType":"runtime","name":"strands","deploymentState":"deployed","arn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"}]}`

type runtimeSubprocessHelperReport struct {
	TokenEnvPresent bool              `json:"tokenEnvPresent"`
	TokenValueNames []string          `json:"tokenValueNames"`
	AWSNames        []string          `json:"awsNames"`
	Values          map[string]string `json:"values"`
}

// TestRuntimeSubprocessHelperProcess is re-executed by the temporary command
// shims below. It reports only the canaries and credential presence, rather
// than writing the host's complete environment to disk.
func TestRuntimeSubprocessHelperProcess(_ *testing.T) {
	if os.Getenv("SPINLOOP_RUNTIME_SUBPROCESS_HELPER") != "1" {
		return
	}
	reportPath := os.Getenv("SPINLOOP_RUNTIME_SUBPROCESS_ENV_FILE")
	tokenEnv := os.Getenv("SPINLOOP_RUNTIME_SUBPROCESS_TOKEN_ENV")
	tokenFile := os.Getenv("SPINLOOP_RUNTIME_SUBPROCESS_EXPECTED_TOKEN_FILE")
	if reportPath == "" || tokenFile == "" {
		os.Exit(2)
	}
	tokenData, err := os.ReadFile(tokenFile)
	if err != nil {
		os.Exit(2)
	}
	token := string(tokenData)
	report := runtimeSubprocessHelperReport{Values: make(map[string]string)}
	wantedValues := map[string]bool{
		"PATH": true, "AWS_REGION": true, "AWS_DEFAULT_REGION": true,
		"AWS_PROFILE": true, "AWS_ACCESS_KEY_ID": true,
		"AWS_SECRET_ACCESS_KEY": true, "AWS_SESSION_TOKEN": true,
		"RUNTIME_UNRELATED_CANARY": true,
	}
	for _, entry := range os.Environ() {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if name == tokenEnv {
			report.TokenEnvPresent = true
		}
		if token != "" && value == token {
			report.TokenValueNames = append(report.TokenValueNames, name)
		}
		if strings.HasPrefix(strings.ToUpper(name), "AWS_") {
			report.AWSNames = append(report.AWSNames, name)
		}
		if wantedValues[name] {
			report.Values[name] = value
		}
	}
	data, err := json.Marshal(report)
	if err != nil {
		os.Exit(2)
	}
	if err := os.WriteFile(reportPath, data, 0o600); err != nil {
		os.Exit(2)
	}
	for _, arg := range os.Args[1:] {
		if arg == "--version" {
			fmt.Print("10.33.0\n")
		}
		if arg == "status" {
			fmt.Print(runtimeSubprocessHelperStatus)
			break
		}
	}
	os.Exit(0)
}

func installRuntimeSubprocessHelper(t *testing.T) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	quoted := "'" + strings.ReplaceAll(executable, "'", "'\"'\"'") + "'"
	script := "#!/bin/sh\nexec " + quoted + " -test.run=^TestRuntimeSubprocessHelperProcess$ -- \"$@\"\n"
	for _, name := range []string{"agentcore", "npm"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func runtimeSubprocessHelperEnvFile(t *testing.T, tokenEnv, token string) string {
	t.Helper()
	reportPath := filepath.Join(t.TempDir(), "environment.json")
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPINLOOP_RUNTIME_SUBPROCESS_HELPER", "1")
	t.Setenv("SPINLOOP_RUNTIME_SUBPROCESS_ENV_FILE", reportPath)
	t.Setenv("SPINLOOP_RUNTIME_SUBPROCESS_TOKEN_ENV", tokenEnv)
	t.Setenv("SPINLOOP_RUNTIME_SUBPROCESS_EXPECTED_TOKEN_FILE", tokenFile)
	return reportPath
}

func readRuntimeSubprocessHelperReport(t *testing.T, path string) runtimeSubprocessHelperReport {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var report runtimeSubprocessHelperReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func setRuntimeSubprocessCanaries(t *testing.T) {
	t.Helper()
	for name, value := range map[string]string{
		"AWS_REGION":               "eu-west-1",
		"AWS_DEFAULT_REGION":       "eu-west-1",
		"AWS_PROFILE":              "runtime-aws-profile",
		"AWS_ACCESS_KEY_ID":        "runtime-aws-access-key",
		"AWS_SECRET_ACCESS_KEY":    "runtime-aws-secret-key",
		"AWS_SESSION_TOKEN":        "runtime-aws-session-token",
		"RUNTIME_UNRELATED_CANARY": "preserved",
	} {
		t.Setenv(name, value)
	}
}

func assertRuntimeSubprocessEnvironment(t *testing.T, report runtimeSubprocessHelperReport, tokenEnv string, preserveAWS bool) {
	t.Helper()
	if !preserveAWS && len(report.AWSNames) > 0 {
		t.Errorf("npm subprocess retained AWS settings: %v", report.AWSNames)
	}
	if report.TokenEnvPresent {
		t.Errorf("%s remained in the subprocess environment", tokenEnv)
	}
	for _, name := range report.TokenValueNames {
		t.Errorf("subprocess variable %s contains the resolved token", name)
	}
	for name, want := range map[string]string{
		"AWS_REGION":               "eu-west-1",
		"AWS_DEFAULT_REGION":       "eu-west-1",
		"AWS_PROFILE":              "runtime-aws-profile",
		"AWS_ACCESS_KEY_ID":        "runtime-aws-access-key",
		"AWS_SECRET_ACCESS_KEY":    "runtime-aws-secret-key",
		"AWS_SESSION_TOKEN":        "runtime-aws-session-token",
		"RUNTIME_UNRELATED_CANARY": "preserved",
	} {
		if !preserveAWS && strings.HasPrefix(name, "AWS_") {
			continue
		}
		if got := report.Values[name]; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if got, want := report.Values["PATH"], os.Getenv("PATH"); got != want {
		t.Errorf("PATH = %q, want the preserved value %q", got, want)
	}
}

func TestRuntimeSubprocessEnvironmentIsolation(t *testing.T) {
	for _, tokenEnv := range []string{"CUSTOM_GATEWAY_TOKEN", fleet.DefaultGatewayTokenEnv} {
		for _, operation := range []string{"step", "capture", "npm", "preflight"} {
			tokenEnv, operation := tokenEnv, operation
			t.Run(tokenEnv+"/"+operation, func(t *testing.T) {
				installRuntimeSubprocessHelper(t)
				const token = "gateway-token-canary"
				reportPath := runtimeSubprocessHelperEnvFile(t, tokenEnv, token)
				t.Setenv(tokenEnv, token)
				t.Setenv("RUNTIME_GATEWAY_TOKEN_COPY", token)
				if tokenEnv != fleet.DefaultGatewayTokenEnv {
					t.Setenv(fleet.DefaultGatewayTokenEnv, token)
				}
				setRuntimeSubprocessCanaries(t)
				env := runtimeSubprocessEnv(tokenEnv, token)
				project := runtimeProject(t)

				switch operation {
				case "step":
					if err := runRuntimeStep(project, []string{"build"}, nil, env); err != nil {
						t.Fatalf("runRuntimeStep: %v", err)
					}
				case "capture":
					if _, err := runRuntimeCapture(project, []string{"status", "--json"}, env); err != nil {
						t.Fatalf("runRuntimeCapture: %v", err)
					}
				case "npm":
					if err := runRuntimeNPM(project, []string{"install", "--ignore-scripts", "--no-audit", "--no-fund"}, env); err != nil {
						t.Fatalf("runRuntimeNPM: %v", err)
					}
				case "preflight":
					if err := checkRuntimePackageManager(env); err != nil {
						t.Fatalf("checkRuntimePackageManager: %v", err)
					}
				}

				assertRuntimeSubprocessEnvironment(t, readRuntimeSubprocessHelperReport(t, reportPath), tokenEnv, operation == "step" || operation == "capture")
			})
		}
	}
}

func TestRuntimeStatusFallbackEnvironmentExcludesUnnamedTokens(t *testing.T) {
	project := runtimeProject(t)
	t.Chdir(t.TempDir())
	const token = "unnamed-gateway-token-canary"
	t.Setenv(fleet.DefaultGatewayTokenEnv, token)
	t.Setenv("RUNTIME_GATEWAY_TOKEN_COPY", token)
	setRuntimeSubprocessCanaries(t)
	var captured []string
	orig := runRuntimeCapture
	t.Cleanup(func() { runRuntimeCapture = orig })
	runRuntimeCapture = func(_ string, _ []string, env []string) (string, error) {
		captured = append([]string(nil), env...)
		return runtimeSubprocessHelperStatus, nil
	}
	env := runtimeStatusSubprocessEnv(runtimeFactoryFields{})
	if _, err := readRuntimeStatus(project, env); err != nil {
		t.Fatal(err)
	}
	awsRegionPreserved, pathPreserved := false, false
	for _, entry := range captured {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if name == fleet.DefaultGatewayTokenEnv || value == token {
			t.Errorf("fallback subprocess retained gateway credential %s", name)
		}
		if name == "RUNTIME_UNRELATED_CANARY" {
			t.Errorf("fallback subprocess retained unrelated environment %s", name)
		}
		if name == "AWS_REGION" && value == "eu-west-1" {
			awsRegionPreserved = true
		}
		if name == "PATH" {
			pathPreserved = value != ""
		}
	}
	if !awsRegionPreserved || !pathPreserved {
		t.Fatal("fallback subprocess lost PATH or AWS region")
	}
}

func TestRuntimeStatusSubprocessEnvironmentIsolationFromDotEnv(t *testing.T) {
	for _, tokenEnv := range []string{"DOTENV_GATEWAY_TOKEN", fleet.DefaultGatewayTokenEnv} {
		tokenEnv := tokenEnv
		t.Run(tokenEnv, func(t *testing.T) {
			installRuntimeSubprocessHelper(t)
			const token = "dotenv-gateway-token-canary"
			reportPath := runtimeSubprocessHelperEnvFile(t, tokenEnv, token)
			project := statusProject(t)
			t.Chdir(t.TempDir())
			mustWrite(t, "factory.yaml", "dispatch: agentcore\n"+
				"dispatch-agentcore-project: "+project+"\n"+
				"dispatch-agentcore-runtime: strands\n"+
				"model: qwen3.6-27b\n")
			fleetBody := "gateway:\n  url: https://abc123.lambda-url.us-east-1.on.aws\n"
			if tokenEnv != fleet.DefaultGatewayTokenEnv {
				fleetBody += "  tokenEnv: " + tokenEnv + "\n"
			}
			fleetBody += "nodes:\n  - name: qwen\n    kind: cloud\n"
			mustWrite(t, "fleet.yaml", fleetBody)
			mustWrite(t, ".env", tokenEnv+"="+token+"\n")
			// An empty exported value makes fleet's resolver fall through to the
			// adjacent .env, as it does for a genuinely unset variable.
			t.Setenv(tokenEnv, "")
			t.Setenv("RUNTIME_DOTENV_TOKEN_COPY", token)
			setRuntimeSubprocessCanaries(t)

			captureStdout(t, func() {
				if err := runRuntimeStatus("", "", "", false); err != nil {
					t.Fatalf("runRuntimeStatus: %v", err)
				}
			})
			assertRuntimeSubprocessEnvironment(t, readRuntimeSubprocessHelperReport(t, reportPath), tokenEnv, true)
		})
	}
}
