package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/daemonclient"
	"github.com/spinloop-ai/spinloop/internal/envref"
	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/opencode"
	"github.com/spinloop-ai/spinloop/internal/preset"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
	"github.com/spinloop-ai/spinloop/internal/spinloopsrc"
)

// daemonEnvScope records every variable touched while a Spinloop's environment
// is layered. Existing parsers read os.Getenv, so the scope is restored before
// the command returns; no resolved environment is written to disk.
type daemonEnvScope struct {
	original map[string]daemonEnvValue
	closed   bool
}

type daemonEnvValue struct {
	value string
	set   bool
}

func (s *daemonEnvScope) capture(keys map[string]bool) {
	s.original = make(map[string]daemonEnvValue, len(keys))
	for key := range keys {
		value, set := os.LookupEnv(key)
		s.original[key] = daemonEnvValue{value: value, set: set}
	}
}

func (s *daemonEnvScope) Close() {
	if s == nil || s.closed {
		return
	}
	for key, original := range s.original {
		if original.set {
			_ = os.Setenv(key, original.value)
		} else {
			_ = os.Unsetenv(key)
		}
	}
	s.closed = true
}

type daemonSourceSnapshot struct {
	selection spinloop.Selection
	target    string
	alias     string
}

type daemonStartPlan struct {
	client  *daemonclient.Client
	request daemon.StartRequest
}

func preflightDaemonClientOptions(opts daemonClientOptions) error {
	if _, err := daemonclient.New(opts.daemonURL, ""); err != nil {
		return errors.New("daemon client daemon URL must be an HTTP(S) URL without userinfo, query, or fragment")
	}
	if opts.apiTokenFile != "" && (opts.tokenEnv != "" || opts.authAlias != "") {
		return errors.New("daemon client token sources are ambiguous: pass one of --api-token-file, --token-env, or --auth-alias")
	}
	if opts.tokenEnv != "" && opts.authAlias != "" {
		return errors.New("daemon client token sources are ambiguous: pass one of --token-env or --auth-alias")
	}
	if opts.tokenEnv != "" && !validDaemonEnvName(opts.tokenEnv) {
		return errors.New("daemon client token environment name is invalid")
	}
	if opts.engineKeyEnv != "" && !validDaemonEnvName(opts.engineKeyEnv) {
		return errors.New("daemon client engine key environment name is invalid")
	}
	if opts.authAlias != "" {
		if err := config.ValidAliasName(opts.authAlias); err != nil {
			return errors.New("daemon client authentication alias is invalid")
		}
	}
	return nil
}

func validDaemonEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func readExplicitDaemonToken(opts daemonClientOptions) (string, error) {
	if opts.apiTokenFile == "" {
		return "", nil
	}
	data, err := os.ReadFile(opts.apiTokenFile)
	if err != nil {
		return "", errors.New("daemon client could not read the daemon token file")
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("daemon client daemon token file is empty")
	}
	return token, nil
}

func daemonClientForRead(opts daemonClientOptions) (*daemonclient.Client, error) {
	if err := preflightDaemonClientOptions(opts); err != nil {
		return nil, err
	}
	explicitToken, err := readExplicitDaemonToken(opts)
	if err != nil {
		return nil, err
	}
	token := explicitToken
	if token == "" {
		if opts.authAlias != "" {
			token, err = resolveDaemonAuthAliasToken(opts.authAlias, opts.tokenEnv, os.Getenv(config.DirEnvVar))
		} else if opts.tokenEnv != "" {
			token = os.Getenv(opts.tokenEnv)
			if token == "" {
				return nil, fmt.Errorf("daemon client token variable %q is not set", opts.tokenEnv)
			}
		} else {
			token = os.Getenv(daemon.TokenEnvVar)
		}
	}
	return newDaemonClientWithToken(opts, token)
}

func newDaemonClientWithToken(opts daemonClientOptions, token string) (*daemonclient.Client, error) {
	client, err := daemonclient.New(opts.daemonURL, token)
	if err != nil {
		return nil, errors.New("daemon client daemon URL is invalid")
	}
	if token == "" && !daemonClientLoopback(client.BaseURL) {
		return nil, errors.New("daemon client authentication is required for a non-loopback daemon; select --auth-alias, --token-env, or --api-token-file")
	}
	return client, nil
}

func daemonClientLoopback(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func resolveDaemonStartPlan(sourceArg string, opts daemonClientOptions, explicitToken string) (*daemonStartPlan, error) {
	configDir := os.Getenv(config.DirEnvVar)
	target, alias, err := resolveDaemonSourceArg(sourceArg)
	if err != nil {
		return nil, err
	}
	snapshot, err := readDaemonSource(target, alias)
	if err != nil {
		return nil, err
	}
	scope, err := applyDaemonEnvironment(snapshot.selection, snapshot.target, configDir)
	if err != nil {
		return nil, err
	}
	defer scope.Close()

	resolved, err := resolveSelection(snapshot.selection)
	if err != nil {
		return nil, errors.New("daemon client could not resolve the Spinloop values")
	}
	if err := validateDaemonSourceURLField(resolved.BaseURL, "Spinloop BASEURL"); err != nil {
		return nil, err
	}
	if err := validateDaemonSourceURLField(resolved.Preset, "Spinloop PRESET"); err != nil {
		return nil, err
	}
	engine, err := engineFor(resolved.Provider)
	if err != nil {
		return nil, errors.New("daemon client provider cannot be served")
	}

	engineKey := ""
	if opts.engineKeyEnv != "" {
		engineKey = os.Getenv(opts.engineKeyEnv)
		if engineKey == "" {
			return nil, fmt.Errorf("daemon client engine key variable %q is not set", opts.engineKeyEnv)
		}
		if engine.apiKeyFileFlag == "" {
			return nil, errors.New("daemon client engine does not support key-file credentials")
		}
	} else if engine.apiKeyFileFlag == "" {
		// Inline PARAM credentials are known before a preset is needed. Refuse
		// them before any preset fetch, rather than discovering the unsupported
		// runner only after network I/O.
		inline := make([]preset.Param, len(resolved.Params))
		for i, param := range resolved.Params {
			inline[i] = preset.Param{Key: param.Key, Value: param.Value}
		}
		if credential := credentialFromLayers(engine, inline); credential.Form != "" {
			return nil, errors.New("daemon client engine does not support key-file credentials")
		}
	}
	pre, err := readDaemonPreset(resolved, snapshot.target)
	if err != nil {
		return nil, err
	}
	dc, credential, err := deployConfigWithCredential(resolved, snapshot.target, deployTarget{
		runner:         nodeRunnerFor,
		owns:           isNodeOwned,
		carriesBaseURL: true,
	}, pre)
	if err != nil {
		return nil, errors.New("daemon client could not derive the start request")
	}
	if credential.Form == "file" {
		return nil, errors.New("daemon client credential file references are unsupported; use --engine-key-env")
	}
	if credential.Key != "" && opts.engineKeyEnv == "" {
		engineKey = credential.Key
	}
	if engineKey != "" && engine.apiKeyFileFlag == "" {
		return nil, errors.New("daemon client engine does not support key-file credentials")
	}

	// The selected alias can supply both credentials. If a different
	// authentication alias was explicitly selected, close this scope first so
	// its values cannot accidentally win the other alias's .env gaps.
	if opts.authAlias != "" && opts.authAlias != snapshot.alias {
		scope.Close()
		token, err := resolveDaemonAuthAliasToken(opts.authAlias, opts.tokenEnv, configDir)
		if err != nil {
			return nil, err
		}
		return newDaemonStartPlan(opts, dc, engineKey, token)
	}
	token := explicitToken
	if token == "" {
		token, err = daemonTokenFromScope(scope, opts.tokenEnv)
		if err != nil {
			return nil, err
		}
	}
	return newDaemonStartPlan(opts, dc, engineKey, token)
}

func newDaemonStartPlan(opts daemonClientOptions, dc inference.DeployConfig, engineKey, token string) (*daemonStartPlan, error) {
	if token != "" {
		if strings.Contains(engineKey, token) {
			return nil, errors.New("daemon client daemon token and engine credential must be distinct")
		}
		data, err := json.Marshal(dc)
		if err != nil || strings.Contains(string(data), token) {
			return nil, errors.New("daemon client daemon token must not enter deploy fields")
		}
	}
	client, err := newDaemonClientWithToken(opts, token)
	if err != nil {
		return nil, err
	}
	if engineKey != "" {
		client.Secrets = append(client.Secrets, engineKey)
	}
	return &daemonStartPlan{client: client, request: daemon.StartRequest{DeployConfig: dc, EngineAPIKey: engineKey}}, nil
}

func resolveDaemonSourceArg(arg string) (string, string, error) {
	if arg == "" {
		name := cliViper.GetString("alias")
		if name == "" {
			return "", "", errors.New("daemon client start requires a Spinloop alias or SPINLOOP_ALIAS")
		}
		target, err := lookupDaemonAlias(name)
		return target, name, err
	}
	if spinloopsrc.IsURL(arg) || !config.NameShaped(arg) || namesAnSpinloop(arg) {
		return arg, "", nil
	}
	target, err := lookupDaemonAlias(arg)
	if err != nil {
		return "", "", err
	}
	return target, arg, nil
}

func lookupDaemonAlias(name string) (string, error) {
	if err := config.ValidAliasName(name); err != nil {
		return "", errors.New("daemon client alias name is invalid")
	}
	file, err := config.Load()
	if err != nil {
		return "", errors.New("daemon client could not read the alias registry")
	}
	target, ok := file.Alias(name)
	if !ok {
		return "", fmt.Errorf("daemon client alias %q is not registered", name)
	}
	if !spinloopsrc.IsURL(target) {
		if _, err := os.Stat(target); err != nil {
			return "", fmt.Errorf("daemon client alias %q points at a missing Spinloop", name)
		}
	}
	return target, nil
}

func readDaemonSource(target, alias string) (daemonSourceSnapshot, error) {
	if spinloopsrc.IsURL(target) {
		if err := validateDaemonSourceURLField(target, "Spinloop source"); err != nil {
			return daemonSourceSnapshot{}, err
		}
		if strings.HasSuffix(target, "/") {
			target += spinloop.DefaultFile
		}
	} else if info, err := os.Stat(target); err == nil && info.IsDir() {
		target = filepath.Join(target, spinloop.DefaultFile)
	}
	data, err := spinloopsrc.Fetch(target)
	if err != nil {
		return daemonSourceSnapshot{}, errors.New("daemon client could not read the Spinloop source")
	}
	selection, err := spinloop.Parse(data)
	if err != nil {
		return daemonSourceSnapshot{}, errors.New("daemon client could not parse the Spinloop source")
	}
	return daemonSourceSnapshot{selection: selection, target: target, alias: alias}, nil
}

func validateDaemonSourceURLField(value, field string) error {
	if value == "" {
		return nil
	}
	if !spinloopsrc.IsURL(value) && !strings.Contains(value, "://") {
		// A bare BASEURL may still carry userinfo even though it is not a
		// fetchable Spinloop source URL.
		if field == "Spinloop BASEURL" && strings.Contains(value, "@") {
			u, err := url.Parse("http://" + value)
			if err == nil && u.User != nil {
				return fmt.Errorf("daemon client %s must not contain credential-bearing URL components", field)
			}
		}
		return nil
	}
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("daemon client %s must not contain credential-bearing URL components", field)
	}
	return nil
}

func readDaemonPreset(selection spinloop.Selection, source string) (*preset.Preset, error) {
	if selection.Preset == "" {
		return nil, nil
	}
	path, err := resolvePresetPath(selection.Preset, source)
	if err != nil {
		return nil, errors.New("daemon client could not resolve the preset source")
	}
	if err := validateDaemonSourceURLField(path, "preset source"); err != nil {
		return nil, err
	}
	data, err := spinloopsrc.Fetch(path)
	if err != nil {
		return nil, errors.New("daemon client could not read the preset source")
	}
	parsed, err := preset.Parse(data)
	if err != nil {
		return nil, errors.New("daemon client could not parse the preset source")
	}
	return &parsed, nil
}

func applyDaemonEnvironment(selection spinloop.Selection, source, configDir string) (*daemonEnvScope, error) {
	scope := &daemonEnvScope{}
	keys := map[string]bool{config.DirEnvVar: true}
	var vars map[string]string
	if !spinloopsrc.IsURL(source) {
		var err error
		vars, err = opencode.ParseEnvFile(filepath.Join(filepath.Dir(source), ".env"))
		if err != nil {
			return nil, errors.New("daemon client could not read the adjacent environment file")
		}
		for key := range vars {
			keys[key] = true
		}
	}
	for _, entry := range selection.Env {
		keys[entry.Key] = true
	}
	scope.capture(keys)
	if !spinloopsrc.IsURL(source) {
		for key, value := range vars {
			if os.Getenv(key) == "" {
				if err := os.Setenv(key, value); err != nil {
					scope.Close()
					return nil, errors.New("daemon client could not layer the adjacent environment file")
				}
			}
		}
	}
	for _, entry := range selection.Env {
		value, err := envref.Expand(entry.Value)
		if err != nil {
			scope.Close()
			return nil, errors.New("daemon client could not resolve an environment value")
		}
		if err := os.Setenv(entry.Key, value); err != nil {
			scope.Close()
			return nil, errors.New("daemon client could not layer the Spinloop environment")
		}
	}
	// A file layer must never redirect the registry or daemon state. Restore
	// the process's original value (including an explicitly supplied one).
	if err := os.Setenv(config.DirEnvVar, configDir); err != nil {
		scope.Close()
		return nil, errors.New("daemon client could not restore the config directory")
	}
	return scope, nil
}

func daemonTokenFromScope(scope *daemonEnvScope, tokenEnv string) (string, error) {
	key := tokenEnv
	if key == "" {
		key = daemon.TokenEnvVar
	}
	token := os.Getenv(key)
	if token == "" && tokenEnv != "" {
		return "", fmt.Errorf("daemon client token variable %q is not set", tokenEnv)
	}
	return token, nil
}

func resolveDaemonAuthAliasToken(alias, tokenEnv, configDir string) (string, error) {
	target, err := lookupDaemonAlias(alias)
	if err != nil {
		return "", err
	}
	snapshot, err := readDaemonSource(target, alias)
	if err != nil {
		return "", err
	}
	scope, err := applyDaemonEnvironment(snapshot.selection, snapshot.target, configDir)
	if err != nil {
		return "", err
	}
	defer scope.Close()
	return daemonTokenFromScope(scope, tokenEnv)
}
