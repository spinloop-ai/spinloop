package main

import (
	"bytes"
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
	daemonURL := opts.daemonURL
	if daemonURL == "" {
		daemonURL = daemonclient.DefaultBaseURL
	}
	if err := daemonclient.ValidateURL(daemonURL, nil); err != nil {
		return errors.New("daemon client daemon URL must be an HTTP(S) URL without userinfo, query, fragment, or credential references")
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
	// Read operations have no start alias from which to inherit a credential.
	// Ambient SPINLOOP_API_TOKEN is deliberately not a fallback: the caller
	// must select a token source explicitly for list, metrics, and stop.
	if opts.apiTokenFile == "" && opts.authAlias == "" && opts.tokenEnv == "" {
		return nil, errors.New("daemon client authentication is required; select an explicit credential with --auth-alias, --token-env, or --api-token-file")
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
		}
	}
	if token == "" {
		return nil, errors.New("daemon client read authentication requires a non-empty explicit token")
	}
	return newDaemonClientWithToken(opts, token)
}

func newDaemonClientWithToken(opts daemonClientOptions, token string, additionalSecrets ...string) (*daemonclient.Client, error) {
	client, err := daemonclient.New(opts.daemonURL, token)
	if err != nil {
		return nil, errors.New("daemon client daemon URL is invalid")
	}
	secrets := append([]string{}, additionalSecrets...)
	if token != "" {
		secrets = append(secrets, token)
	}
	if err := daemonclient.ValidateURL(client.BaseURL, secrets); err != nil {
		return nil, errors.New("daemon client daemon URL contains a credential")
	}
	client.Secrets = append(client.Secrets, secrets...)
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

func resolveDaemonStartPlan(sourceArg string, opts daemonClientOptions, explicitToken string, initialSecrets ...string) (*daemonStartPlan, error) {
	knownSecrets := append([]string{}, initialSecrets...)
	knownSecrets = appendDaemonSecret(knownSecrets, explicitToken)
	knownSecrets = appendDaemonEnvironmentSecrets(knownSecrets, opts)
	configDir := os.Getenv(config.DirEnvVar)
	target, alias, err := resolveDaemonSourceArg(sourceArg)
	if err != nil {
		return nil, err
	}
	snapshot, err := readDaemonSource(target, alias, knownSecrets...)
	if err != nil {
		return nil, err
	}
	if err := validateDaemonRawSelection(snapshot.selection, knownSecrets); err != nil {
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
	if err := validateDaemonReferenceExpansion(snapshot.selection, resolved); err != nil {
		return nil, err
	}
	knownSecrets = appendDaemonEnvironmentSecrets(knownSecrets, opts)
	if err := validateDaemonResolvedSelection(resolved, knownSecrets); err != nil {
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
		knownSecrets = appendDaemonSecret(knownSecrets, engineKey)
	}
	paramLayer, err := selectionParams(resolved)
	if err != nil {
		return nil, errors.New("daemon client could not resolve Spinloop parameters")
	}
	inlineCredentials := inspectDaemonCredentials(engine, paramLayer)
	if inlineCredentials.file {
		return nil, errors.New("daemon client credential file references are unsupported; use --engine-key-env")
	}
	if inlineCredentials.literal && engine.apiKeyFileFlag == "" {
		return nil, errors.New("daemon client engine does not support key-file credentials")
	}
	knownSecrets = appendDaemonSecrets(knownSecrets, inlineCredentials.values...)
	if opts.engineKeyEnv == "" && len(inlineCredentials.values) > 0 {
		engineKey = inlineCredentials.values[len(inlineCredentials.values)-1]
	}

	// All values known before the preset fetch are checked against both URL
	// fields and the daemon target. This catches remote PRESET expansion and
	// token/engine-key-bearing paths before either can be requested.
	if err := validateDaemonSourceURLField(resolved.BaseURL, "Spinloop BASEURL", knownSecrets...); err != nil {
		return nil, err
	}
	if err := validateDaemonSourceURLField(resolved.Preset, "Spinloop PRESET", knownSecrets...); err != nil {
		return nil, err
	}
	if err := validateDaemonURLWithSecrets(opts.daemonURL, knownSecrets); err != nil {
		return nil, err
	}
	pre, err := readDaemonPreset(resolved, snapshot.target, knownSecrets...)
	if err != nil {
		return nil, err
	}
	global, params, err := daemonPresetLayers(pre, resolved.Alias)
	if err != nil {
		return nil, errors.New("daemon client could not select the preset section")
	}
	allCredentials := inspectDaemonCredentials(engine, global, params, paramLayer)
	if allCredentials.file {
		return nil, errors.New("daemon client credential file references are unsupported; use --engine-key-env")
	}
	if allCredentials.literal && engine.apiKeyFileFlag == "" {
		return nil, errors.New("daemon client engine does not support key-file credentials")
	}
	knownSecrets = appendDaemonSecrets(knownSecrets, allCredentials.values...)
	// Derive the config with credential metadata only after all file and
	// literal forms have been checked. The derivation performs no fetch because
	// pre is the parsed preset from this snapshot.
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
	knownSecrets = appendDaemonSecret(knownSecrets, engineKey)

	token := explicitToken
	if token == "" {
		if opts.authAlias != "" && opts.authAlias != snapshot.alias {
			// Close the selected alias scope before resolving a different auth
			// alias so its values cannot win through the other alias's .env.
			scope.Close()
			token, err = resolveDaemonAuthAliasToken(opts.authAlias, opts.tokenEnv, configDir, knownSecrets...)
			if err != nil {
				return nil, err
			}
		} else {
			token, err = daemonTokenFromScope(scope, opts.tokenEnv)
			if err != nil {
				return nil, err
			}
		}
	}
	if token == "" && (opts.apiTokenFile != "" || opts.authAlias != "" || opts.tokenEnv != "") {
		return nil, errors.New("daemon client explicit daemon credential is empty")
	}
	knownSecrets = appendDaemonSecret(knownSecrets, token)
	if err := validateDaemonURLWithSecrets(opts.daemonURL, knownSecrets); err != nil {
		return nil, err
	}
	return newDaemonStartPlan(opts, dc, engineKey, token, knownSecrets...)
}

type daemonCredentialInventory struct {
	file    bool
	literal bool
	values  []string
}

// daemonCredentialInventory inspects every layer, rather than only the last
// credential. A file reference anywhere is rejected even if a later literal
// would otherwise override it.
func inspectDaemonCredentials(engine serveEngine, layers ...[]preset.Param) daemonCredentialInventory {
	var inventory daemonCredentialInventory
	for _, layer := range layers {
		for _, param := range layer {
			key := strings.TrimLeft(param.Key, "-")
			switch engine.dialect.CanonicalKey(key) {
			case "api-key-file":
				inventory.file = true
			case "api-key", "hf-token":
				if strings.TrimSpace(param.Value) == "" || daemonclient.ContainsCredentialReference(param.Value) {
					inventory.file = true
					continue
				}
				inventory.literal = true
				inventory.values = appendDaemonSecret(inventory.values, param.Value)
			}
		}
	}
	return inventory
}

func daemonPresetLayers(pre *preset.Preset, alias string) ([]preset.Param, []preset.Param, error) {
	if pre == nil {
		return nil, nil, nil
	}
	section, err := pre.Select(alias)
	if err != nil {
		return nil, nil, err
	}
	return pre.Global, section.Params, nil
}

func appendDaemonSecret(secrets []string, value string) []string {
	if value == "" {
		return secrets
	}
	for _, existing := range secrets {
		if existing == value {
			return secrets
		}
	}
	return append(secrets, value)
}

func appendDaemonSecrets(secrets []string, values ...string) []string {
	for _, value := range values {
		secrets = appendDaemonSecret(secrets, value)
	}
	return secrets
}

func appendDaemonEnvironmentSecrets(secrets []string, opts daemonClientOptions) []string {
	secrets = appendDaemonSecret(secrets, os.Getenv(daemon.TokenEnvVar))
	secrets = appendDaemonSecret(secrets, os.Getenv("ENGINE_KEY"))
	if opts.tokenEnv != "" {
		secrets = appendDaemonSecret(secrets, os.Getenv(opts.tokenEnv))
	}
	if opts.engineKeyEnv != "" {
		secrets = appendDaemonSecret(secrets, os.Getenv(opts.engineKeyEnv))
	}
	return secrets
}

func validateDaemonRawSelection(selection spinloop.Selection, secrets []string) error {
	for _, value := range []string{
		selection.Provider, selection.Model, selection.Alias, selection.Context,
		selection.Output, selection.Parallel, selection.BaseURL,
	} {
		if daemonclient.ContainsCredentialReference(value) {
			return errors.New("daemon client credential reference must not enter deploy fields or URLs")
		}
	}
	for _, field := range []struct {
		key   string
		value string
	}{{"model", selection.Model}, {"base-url", selection.BaseURL}} {
		if err := daemonclient.ValidateURLReference(field.value, secrets); err != nil {
			return errors.New("daemon client Spinloop URL contains an unsafe component")
		}
		if err := daemonclient.ValidateURLParameter(field.key, field.value, secrets); err != nil {
			return errors.New("daemon client Spinloop URL contains an unsafe component")
		}
	}
	if err := daemonclient.ValidateURLReference(selection.Preset, secrets); err != nil {
		return errors.New("daemon client Spinloop URL contains an unsafe component")
	}
	for _, param := range selection.Params {
		if daemonclient.ContainsCredentialReference(param.Value) {
			return errors.New("daemon client PARAM environment references are not allowed")
		}
		if err := daemonclient.ValidateURLParameter(param.Key, param.Value, secrets); err != nil {
			return errors.New("daemon client PARAM contains an unsafe URL")
		}
	}
	return nil
}

// A remote PRESET URL must be literal before it is fetched. Otherwise an
// arbitrary environment reference could expand to a custom-named secret in the
// request path. Local preset paths may still use safe environment expansion;
// an empty expansion is refused rather than silently dropping the preset.
func validateDaemonReferenceExpansion(raw, resolved spinloop.Selection) error {
	if daemonclient.ContainsCredentialReference(raw.Preset) &&
		(resolved.Preset == "" || spinloopsrc.IsURL(resolved.Preset)) {
		return errors.New("daemon client remote PRESET URLs must not contain environment references")
	}
	return nil
}

func validateDaemonResolvedSelection(selection spinloop.Selection, secrets []string) error {
	for _, value := range []string{
		selection.Provider, selection.Model, selection.Alias, selection.Context,
		selection.Output, selection.Parallel,
	} {
		if daemonclient.ValueContainsSecret(value, secrets) || daemonclient.ContainsCredentialReference(value) {
			return errors.New("daemon client credential must not enter Spinloop values")
		}
	}
	return nil
}

func validateDaemonURLWithSecrets(raw string, secrets []string) error {
	if raw == "" {
		raw = daemonclient.DefaultBaseURL
	}
	if err := daemonclient.ValidateURL(raw, secrets); err != nil {
		return errors.New("daemon client daemon URL is malformed or contains a credential")
	}
	return nil
}

func newDaemonStartPlan(opts daemonClientOptions, dc inference.DeployConfig, engineKey, token string, knownSecrets ...string) (*daemonStartPlan, error) {
	allSecrets := appendDaemonSecrets(knownSecrets, token, engineKey)
	if token != "" && engineKey != "" && (strings.Contains(token, engineKey) || strings.Contains(engineKey, token)) {
		return nil, errors.New("daemon client daemon token and engine credential must be distinct")
	}
	if err := validateDaemonDeployConfig(dc, allSecrets); err != nil {
		return nil, err
	}
	if err := validateDaemonURLWithSecrets(opts.daemonURL, allSecrets); err != nil {
		return nil, err
	}
	client, err := newDaemonClientWithToken(opts, token, allSecrets...)
	if err != nil {
		return nil, err
	}
	client.Secrets = appendDaemonSecrets(client.Secrets, allSecrets...)
	return &daemonStartPlan{client: client, request: daemon.StartRequest{DeployConfig: dc, EngineAPIKey: engineKey}}, nil
}

// validateDaemonDeployConfig checks the complete deploy config and the argv
// derived from it. EngineAPIKey is deliberately separate and is checked by the
// transport with its single allowed field; nothing else may contain it.
func validateDaemonDeployConfig(dc inference.DeployConfig, secrets []string) error {
	data, err := json.Marshal(dc)
	if err != nil {
		return errors.New("daemon client could not inspect the deploy config")
	}
	if contains, err := daemonclient.JSONContainsSecret(data, secrets); err != nil || contains {
		return errors.New("daemon client credential must not enter deploy fields")
	}
	if contains, err := daemonclient.JSONContainsReference(data); err != nil || contains {
		return errors.New("daemon client credential reference must not enter deploy fields")
	}
	if err := daemonclient.ValidateServeArgs(dc.ServeArgs, secrets); err != nil {
		return errors.New("daemon client deploy config contains an unsafe URL")
	}
	engine, err := engineFor(dc.Runner)
	if err != nil {
		return errors.New("daemon client provider cannot be served")
	}
	argv, err := argvFromDeployConfig(engine, dc)
	if err != nil {
		return errors.New("daemon client could not derive the engine arguments")
	}
	argvData, err := json.Marshal(argv)
	if err != nil {
		return errors.New("daemon client could not inspect the engine arguments")
	}
	if contains, err := daemonclient.JSONContainsSecret(argvData, secrets); err != nil || contains {
		return errors.New("daemon client credential must not enter derived engine arguments")
	}
	if contains, err := daemonclient.JSONContainsReference(argvData); err != nil || contains {
		return errors.New("daemon client credential reference must not enter derived engine arguments")
	}
	if err := daemonclient.ValidateServeArgs(argv, secrets); err != nil {
		return errors.New("daemon client derived engine argument contains an unsafe URL")
	}
	for _, arg := range argv {
		if daemonCredentialArgument(arg) {
			return errors.New("daemon client credential flag must not enter derived engine arguments")
		}
	}
	return nil
}

func daemonCredentialArgument(value string) bool {
	if !strings.HasPrefix(value, "-") {
		return false
	}
	name := strings.TrimLeft(value, "-")
	if before, _, found := strings.Cut(name, "="); found {
		name = before
	}
	name = strings.ToLower(strings.ReplaceAll(name, "_", "-"))
	switch name {
	case "api-key", "hf-token", "api-key-file", "hft":
		return true
	}
	return false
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

func readDaemonSource(target, alias string, secrets ...string) (daemonSourceSnapshot, error) {
	if err := daemonclient.ValidateURLReference(target, secrets); err != nil {
		return daemonSourceSnapshot{}, errors.New("daemon client Spinloop source must not contain credential-bearing or malformed URL components")
	}
	if strings.Contains(target, "://") && !spinloopsrc.IsURL(target) {
		return daemonSourceSnapshot{}, errors.New("daemon client Spinloop source must use HTTP(S)")
	}
	if spinloopsrc.IsURL(target) {
		if err := validateDaemonSourceURLField(target, "Spinloop source", secrets...); err != nil {
			return daemonSourceSnapshot{}, err
		}
		if strings.HasSuffix(target, "/") {
			target += spinloop.DefaultFile
		}
		if err := validateDaemonSourceURLField(target, "Spinloop source", secrets...); err != nil {
			return daemonSourceSnapshot{}, err
		}
	} else if info, err := os.Stat(target); err == nil && info.IsDir() {
		target = filepath.Join(target, spinloop.DefaultFile)
	}
	data, err := spinloopsrc.FetchNoRedirect(target)
	if err != nil {
		return daemonSourceSnapshot{}, errors.New("daemon client could not read the Spinloop source")
	}
	selection, err := spinloop.Parse(data)
	if err != nil {
		return daemonSourceSnapshot{}, errors.New("daemon client could not parse the Spinloop source")
	}
	return daemonSourceSnapshot{selection: selection, target: target, alias: alias}, nil
}

func validateDaemonSourceURLField(value, field string, secrets ...string) error {
	if value == "" {
		return nil
	}
	if daemonclient.ContainsCredentialReference(value) {
		return fmt.Errorf("daemon client %s must not contain credential references", field)
	}
	if err := daemonclient.ValidateURLReference(value, secrets); err != nil {
		return fmt.Errorf("daemon client %s must not contain credential-bearing or malformed URL components", field)
	}
	raw := value
	if field == "Spinloop BASEURL" && !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	if !spinloopsrc.IsURL(raw) && !strings.Contains(raw, "://") {
		// A local PRESET path is not an outbound URL. BASEURL was normalised
		// above so malformed bare host/port values are still parsed and refused.
		return nil
	}
	if err := daemonclient.ValidateURL(raw, secrets); err != nil {
		return fmt.Errorf("daemon client %s must not contain credential-bearing or malformed URL components", field)
	}
	return nil
}

func readDaemonPreset(selection spinloop.Selection, source string, secrets ...string) (*preset.Preset, error) {
	if selection.Preset == "" {
		return nil, nil
	}
	if err := validateDaemonSourceURLField(selection.Preset, "Spinloop PRESET", secrets...); err != nil {
		return nil, err
	}
	path, err := resolvePresetPath(selection.Preset, source)
	if err != nil {
		return nil, errors.New("daemon client could not resolve the preset source")
	}
	if err := validateDaemonSourceURLField(path, "preset source", secrets...); err != nil {
		return nil, err
	}
	data, err := spinloopsrc.FetchNoRedirect(path)
	if err != nil {
		return nil, errors.New("daemon client could not read the preset source")
	}
	if bytes.Contains(data, []byte("$")) {
		return nil, errors.New("daemon client preset environment references are not allowed")
	}
	parsed, err := preset.Parse(data)
	if err != nil {
		return nil, errors.New("daemon client could not parse the preset source")
	}
	for _, param := range parsed.Global {
		if err := daemonclient.ValidateURLParameter(param.Key, param.Value, secrets); err != nil {
			return nil, errors.New("daemon client preset contains an unsafe URL")
		}
	}
	for _, section := range parsed.Sections {
		for _, param := range section.Params {
			if err := daemonclient.ValidateURLParameter(param.Key, param.Value, secrets); err != nil {
				return nil, errors.New("daemon client preset contains an unsafe URL")
			}
		}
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

func resolveDaemonAuthAliasToken(alias, tokenEnv, configDir string, secrets ...string) (string, error) {
	target, err := lookupDaemonAlias(alias)
	if err != nil {
		return "", err
	}
	snapshot, err := readDaemonSource(target, alias, secrets...)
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
