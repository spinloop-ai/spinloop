package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// modelToken resolves only an explicitly selected daemon credential source.
// It never reads SPINLOOP_API_TOKEN or an adjacent .env file implicitly.
func modelToken(file, envName string) (string, error) {
	if file != "" && envName != "" {
		return "", fmt.Errorf("--api-token-file and --token-env are mutually exclusive")
	}
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("reading daemon token file %s: %w", file, err)
		}
		token := strings.TrimSpace(string(data))
		if token == "" {
			return "", fmt.Errorf("daemon token file %s is empty", file)
		}
		return token, nil
	}
	if envName != "" {
		if !validModelEnvName(envName) {
			return "", fmt.Errorf("invalid --token-env name %q", envName)
		}
		value, ok := os.LookupEnv(envName)
		if !ok || strings.TrimSpace(value) == "" {
			return "", fmt.Errorf("daemon token environment variable %s is unset or empty", envName)
		}
		return value, nil
	}
	return "", nil
}

// daemonEndpointConfig resolves the logical endpoint, optional Unix socket,
// and explicitly selected token. Non-loopback daemons require a bearer token;
// loopback HTTP and owner-only UDS may remain tokenless.
func daemonEndpointConfig(c *cobra.Command, file, envName string) (baseURL, socket, token string, err error) {
	baseURL, socket, err = modelDaemonEndpoint(c)
	if err != nil {
		return "", "", "", err
	}
	token, err = modelToken(file, envName)
	if err != nil {
		return "", "", "", err
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid daemon URL")
	}
	if !modelLoopbackHost(u.Hostname()) && token == "" {
		return "", "", "", fmt.Errorf("non-loopback daemon requires an explicit bearer token")
	}
	return baseURL, socket, token, nil
}

// daemonClientConfig retains the URL/token-only form used by existing callers.
func daemonClientConfig(c *cobra.Command, file, envName string) (string, string, error) {
	baseURL, _, token, err := daemonEndpointConfig(c, file, envName)
	return baseURL, token, err
}

// modelClientConfig retains the model commands' existing entry point.
func modelClientConfig(c *cobra.Command, file, envName string) (string, string, error) {
	return daemonClientConfig(c, file, envName)
}
