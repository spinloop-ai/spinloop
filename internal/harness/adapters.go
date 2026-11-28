package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/catalog"
	"github.com/spinloop-ai/spinloop/internal/contextsize"
	"github.com/spinloop-ai/spinloop/internal/lucinate"
	"github.com/spinloop-ai/spinloop/internal/opencode"
	"github.com/spinloop-ai/spinloop/internal/pi"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
	"github.com/spinloop-ai/spinloop/internal/strands"
)

// modelKey returns the model identifier a harness keys a selection by: the
// friendly ALIAS when given, otherwise the provider-native MODEL. For a single-
// model llama.cpp server the key is only a label, so an ALIAS keeps it readable;
// for an API provider, leaving ALIAS unset keeps the real model id.
func modelKey(sel spinloop.Selection) string {
	if sel.Alias != "" {
		return sel.Alias
	}
	return sel.Model
}

// opencodeHarness configures opencode via ~/.config/opencode/opencode.json.
type opencodeHarness struct{}

func (opencodeHarness) Name() string { return "opencode" }

func (opencodeHarness) Command() string { return "opencode" }

func (opencodeHarness) ConfigPath() (string, error) { return opencode.ResolveConfigFile() }

// opencodeBlock builds the provider block and default model Apply and
// RenderProviderConfig both write, applying the display name, context
// limits and discovered models a selection carries.
func opencodeBlock(p *catalog.Provider, sel spinloop.Selection, contextWindow, outputTokens int, setDefaultModel bool, resolve func(string) string) (map[string]any, string, error) {
	block, defaultModel, err := catalog.BuildProviderBlock(sel.Provider, p, modelKey(sel), sel.BaseURL, resolve)
	if err != nil {
		return nil, "", err
	}
	if !setDefaultModel {
		defaultModel = ""
	}
	// A cloud selection renames the provider after its cloud node and carries a
	// display name to match; opencode's model picker lists providers by that
	// name, so use it in place of the catalogue engine's name to tell the cloud
	// provider apart from a local engine of the same kind.
	if sel.DisplayName != "" {
		block["name"] = sel.DisplayName
	}
	if contextWindow > 0 {
		if models, ok := block["models"].(map[string]any); ok {
			contextsize.Apply(models, contextWindow, outputTokens)
		}
	}
	// DiscoveredModels is set only when the selection named no model or alias
	// to route by (a gateway-routed launch with nothing to route by model),
	// in which case BuildProviderBlock above wrote no models map at all — this
	// is what gives opencode's picker something to show instead of nothing.
	if len(sel.DiscoveredModels) > 0 {
		models, _ := block["models"].(map[string]any)
		if models == nil {
			models = map[string]any{}
		}
		for _, dm := range sel.DiscoveredModels {
			if _, exists := models[dm.ID]; !exists {
				models[dm.ID] = discoveredModelBlock(dm)
			}
		}
		block["models"] = models
	}
	// A selection carrying a managed token file — a gateway whose token
	// spinloop holds on the caller's behalf — references it by path rather
	// than by the key variable: opencode reads the file itself when it loads
	// the config, whatever the environment of the process doing the loading —
	// its background service, typically, was started without the token. The
	// other harnesses resolve their key variable in the launched agent's own
	// process, which the dispatch carries the token in, so they ignore the
	// field and keep the variable's reference.
	if sel.APIKeyFile != "" {
		options, _ := block["options"].(map[string]any)
		if options == nil {
			options = map[string]any{}
		}
		options["apiKey"] = catalog.FileRef(sel.APIKeyFile)
		block["options"] = options
	}
	return block, defaultModel, nil
}

func (opencodeHarness) Apply(p *catalog.Provider, sel spinloop.Selection, contextWindow, outputTokens int, setDefaultModel bool, resolve func(string) string) (Summary, error) {
	block, defaultModel, err := opencodeBlock(p, sel, contextWindow, outputTokens, setDefaultModel, resolve)
	if err != nil {
		return Summary{}, err
	}

	configFile, err := opencode.ResolveConfigFile()
	if err != nil {
		return Summary{}, err
	}
	if err := opencode.WriteConfig(configFile, sel.Provider, block, defaultModel); err != nil {
		return Summary{}, err
	}

	var notes []string
	if opts, ok := block["options"].(map[string]any); ok {
		baseURL, _ := opts["baseURL"].(string)
		if warning := missingKeyWarning(p, baseURL, resolve); warning != "" {
			notes = append(notes, warning)
		} else if ref, ok := opts["apiKey"].(string); ok {
			// A stored key is referenced by its file (catalog.FileRef), which
			// opencode reads itself; anything else is the key variable.
			source := p.APIKeyEnv
			if path, isFile := strings.CutPrefix(ref, "{file:"); isFile {
				source = strings.TrimSuffix(path, "}")
			}
			notes = append(notes, fmt.Sprintf(
				"API key read from %s when opencode runs.", source))
		}
		if b, ok := opts["baseURL"]; ok {
			notes = append(notes, fmt.Sprintf("Base URL: %v", b))
		}
	}
	notes = append(notes, "Run 'opencode' from any directory to use the configuration.")
	return Summary{ConfigPath: configFile, DefaultModel: defaultModel, Notes: notes}, nil
}

func (opencodeHarness) Remove(providerID string, modelKeys []string) (int, error) {
	configFile, err := opencode.ResolveConfigFile()
	if err != nil {
		return 0, err
	}
	return opencode.RemoveConfig(configFile, providerID, modelKeys)
}

func (opencodeHarness) State() (map[string]ProviderState, string, error) {
	configFile, err := opencode.ResolveConfigFile()
	if err != nil {
		return nil, "", err
	}
	states, defaultModel, err := opencode.LoadConfigState(configFile)
	if err != nil {
		return nil, "", err
	}
	out := make(map[string]ProviderState, len(states))
	for id, st := range states {
		out[id] = ProviderState{ModelKeys: st.ModelKeys, BaseURL: st.BaseURL, Contexts: st.Contexts, Outputs: st.Outputs}
	}
	return out, defaultModel, nil
}

// RenderProviderConfig builds the same block Apply would and writes it to a
// path inside a fresh temp directory rather than ConfigPath() — a path
// WriteConfig has never seen merges into nothing, so the bytes read back
// carry this provider alone.
func (opencodeHarness) RenderProviderConfig(p *catalog.Provider, sel spinloop.Selection, resolve func(string) string) ([]byte, error) {
	block, defaultModel, err := opencodeBlock(p, sel, 0, 0, false, resolve)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "spinloop-opencode-render-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "opencode.json")
	if err := opencode.WriteConfig(path, sel.Provider, block, defaultModel); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// discoveredModelBlock is the opencode model entry for a model the gateway
// reported: its name, plus the context and output limits the gateway reported
// for it — the context as reported, the output derived from it the same way
// the Spinloop apply derives it. A model with no reported size carries no
// limits, the same terms it is listed without one.
func discoveredModelBlock(dm spinloop.DiscoveredModel) map[string]any {
	m := map[string]any{"name": dm.ID}
	if dm.ContextSize > 0 {
		m["limit"] = map[string]any{"context": dm.ContextSize, "output": contextsize.DefaultOutput(dm.ContextSize)}
	}
	return m
}

// discoveredPiModel is the Pi model entry for a model the gateway reported, on
// the same terms discoveredModelBlock is built on.
func discoveredPiModel(dm spinloop.DiscoveredModel) catalog.PiModel {
	m := catalog.PiModel{ID: dm.ID}
	if dm.ContextSize > 0 {
		m.ContextWindow = dm.ContextSize
		m.MaxTokens = contextsize.DefaultOutput(dm.ContextSize)
	}
	return m
}

// piHarness configures the Pi coding agent via ~/.pi/agent/models.json.
type piHarness struct{}

func (piHarness) Name() string { return "pi" }

func (piHarness) Command() string { return "pi" }

func (piHarness) ConfigPath() (string, error) { return pi.ConfigPath() }

// piProvider builds the provider Apply and RenderProviderConfig both write,
// adding the discovered models a selection with no model or alias carries.
func piProvider(p *catalog.Provider, sel spinloop.Selection, resolve func(string) string) (catalog.PiProvider, string, error) {
	prov, defaultModel, err := catalog.BuildPiProvider(sel.Provider, p, modelKey(sel), sel.BaseURL, resolve)
	if err != nil {
		return catalog.PiProvider{}, "", err
	}
	// DiscoveredModels is set only when the selection named no model or alias
	// to route by, in which case BuildPiProvider above added no model at all —
	// this is what gives Pi's own /model picker something to show.
	if len(sel.DiscoveredModels) > 0 {
		existing := make(map[string]bool, len(prov.Models))
		for _, m := range prov.Models {
			existing[m.ID] = true
		}
		for _, dm := range sel.DiscoveredModels {
			if !existing[dm.ID] {
				prov.Models = append(prov.Models, discoveredPiModel(dm))
			}
		}
	}
	return prov, defaultModel, nil
}

func (piHarness) Apply(p *catalog.Provider, sel spinloop.Selection, contextWindow, outputTokens int, setDefaultModel bool, resolve func(string) string) (Summary, error) {
	prov, defaultModel, err := piProvider(p, sel, resolve)
	if err != nil {
		return Summary{}, err
	}
	if err := pi.Write(sel.Provider, prov, contextWindow, outputTokens); err != nil {
		return Summary{}, err
	}
	configFile, err := pi.ConfigPath()
	if err != nil {
		return Summary{}, err
	}

	var notes []string
	if warning := missingKeyWarning(p, prov.BaseURL, resolve); warning != "" {
		notes = append(notes, warning)
	} else if prov.APIKey != "" {
		notes = append(notes, fmt.Sprintf("API key referenced as %s (set it in your environment or Pi auth.json).", prov.APIKey))
	}
	if prov.BaseURL != "" {
		notes = append(notes, fmt.Sprintf("Base URL: %s", prov.BaseURL))
	}
	if defaultModel != "" {
		notes = append(notes, fmt.Sprintf("Pi has no default-model setting; select %q in pi with /model.", defaultModel))
	}
	notes = append(notes, "Run 'pi' to use the configuration.")
	// Pi has no persisted default model, so leave Summary.DefaultModel empty and
	// convey the chosen model through the note above.
	return Summary{ConfigPath: configFile, Notes: notes}, nil
}

func (piHarness) Remove(providerID string, modelKeys []string) (int, error) {
	return pi.Remove(providerID, modelKeys)
}

func (piHarness) State() (map[string]ProviderState, string, error) {
	states, err := pi.State()
	if err != nil {
		return nil, "", err
	}
	out := make(map[string]ProviderState, len(states))
	for id, st := range states {
		out[id] = ProviderState{ModelKeys: st.ModelKeys, BaseURL: st.BaseURL, Contexts: st.Contexts, Outputs: st.Outputs}
	}
	return out, "", nil
}

// RenderProviderConfig builds the same provider Apply would and writes it
// to a path inside a fresh temp directory rather than ConfigPath() — a
// path Write has never seen merges into nothing, so the bytes read back
// carry this provider alone.
func (piHarness) RenderProviderConfig(p *catalog.Provider, sel spinloop.Selection, resolve func(string) string) ([]byte, error) {
	prov, _, err := piProvider(p, sel, resolve)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "spinloop-pi-render-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "models.json")
	// contextWindow/outputTokens are 0 here the way a dispatch's Apply call
	// already passes 0: a one-shot launch names its model, not a context
	// override.
	if err := pi.WriteTo(path, sel.Provider, prov, 0, 0); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// lucinateHarness configures the lucinate chat client via
// ~/.lucinate/connections.json, writing one managed OpenAI-compatible
// connection per provider.
type lucinateHarness struct{}

func (lucinateHarness) Name() string { return "lucinate" }

func (lucinateHarness) Command() string { return "lucinate" }

func (lucinateHarness) ConfigPath() (string, error) { return lucinate.ConfigPath() }

func (lucinateHarness) Apply(p *catalog.Provider, sel spinloop.Selection, contextWindow, outputTokens int, setDefaultModel bool, resolve func(string) string) (Summary, error) {
	conn, defaultModel, err := catalog.BuildLucinateConnection(sel.Provider, p, modelKey(sel), sel.BaseURL, resolve)
	if err != nil {
		return Summary{}, err
	}
	if !setDefaultModel {
		defaultModel = ""
	}
	// lucinate speaks to a concrete OpenAI-compatible endpoint, so a connection
	// with no URL cannot work — fail rather than write a dead entry.
	if conn.BaseURL == "" {
		return Summary{}, fmt.Errorf("provider %q needs a base URL for the lucinate harness; set BASEURL in the Spinloop or pass --base-url", sel.Provider)
	}

	// The connection's display name is the provider's, or the selection's display
	// name for a cloud endpoint, so it reads distinctly from a local engine of
	// the same kind — mirroring the opencode adapter.
	name := p.Name
	if name == "" {
		name = sel.Provider
	}
	if sel.DisplayName != "" {
		name = sel.DisplayName
	}

	if err := lucinate.Write(sel.Provider, lucinate.Connection{
		URL:          conn.BaseURL,
		DefaultModel: conn.Model,
		Name:         name,
	}); err != nil {
		return Summary{}, err
	}
	configFile, err := lucinate.ConfigPath()
	if err != nil {
		return Summary{}, err
	}

	var notes []string
	switch {
	case missingKeyWarning(p, conn.BaseURL, resolve) != "":
		notes = append(notes, missingKeyWarning(p, conn.BaseURL, resolve))
	case p.APIKeyEnv != "" && !(p.APIKeyOptional && catalog.IsLocalEndpoint(conn.BaseURL)):
		notes = append(notes, "API key read from LUCINATE_OPENAI_API_KEY when lucinate runs.")
	}
	notes = append(notes, fmt.Sprintf("Base URL: %s", conn.BaseURL))
	notes = append(notes, "Run 'lucinate' to use the configuration.")
	return Summary{ConfigPath: configFile, DefaultModel: defaultModel, Notes: notes}, nil
}

func (lucinateHarness) Remove(providerID string, modelKeys []string) (int, error) {
	return lucinate.Remove(providerID, modelKeys)
}

func (lucinateHarness) State() (map[string]ProviderState, string, error) {
	states, err := lucinate.State()
	if err != nil {
		return nil, "", err
	}
	out := make(map[string]ProviderState, len(states))
	for id, st := range states {
		out[id] = ProviderState{ModelKeys: st.ModelKeys, BaseURL: st.BaseURL, Contexts: st.Contexts, Outputs: st.Outputs}
	}
	// lucinate has no top-level default *model* setting distinct from the
	// connection, so there is none to report.
	return out, "", nil
}

// missingKeyWarning returns a warning when a provider's config is being written
// with no API key while its endpoint is not a local address — a combination
// that writes successfully and then fails on the first request. It happens most
// easily with a provider whose key is optional (the same engine run locally,
// where no key is needed, and remotely, where one is), so nothing errors and
// the config simply cannot authenticate. baseURL is empty when the provider
// declares none.
func missingKeyWarning(p *catalog.Provider, baseURL string, resolve func(string) string) string {
	if p.APIKeyEnv == "" || resolve(p.APIKeyEnv) != "" || catalog.IsLocalEndpoint(baseURL) {
		return ""
	}
	return fmt.Sprintf(
		"Warning: no API key was set, but %s is not a local address, so requests will "+
			"probably be rejected. Set %s and apply again.", baseURL, p.APIKeyEnv)
}

// strandsHarness configures the Strands harness via generated TypeScript
// wrapper files — one per provider, under the spinloop config directory's
// strands/ subdirectory. The wrapper builds the agent the harness launches;
// the file carries the model and the plumbing the selection carries (the
// base URL for a custom endpoint), never credentials.
type strandsHarness struct{}

func (strandsHarness) Name() string { return "strands" }

func (strandsHarness) Command() string { return "strands" }

func (strandsHarness) ConfigPath() (string, error) { return strands.Dir() }

// Apply generates the wrapper for the selection and writes it — the same
// bytes RenderProviderConfig renders, minus the temp-file round-trip. The
// wrapper carries no default model, so Summary.DefaultModel is empty.
func (strandsHarness) Apply(p *catalog.Provider, sel spinloop.Selection, contextWindow, outputTokens int, setDefaultModel bool, resolve func(string) string) (Summary, error) {
	path, err := strands.Write(sel, p, resolve)
	if err != nil {
		return Summary{}, err
	}
	baseURL := strands.ResolveBaseURL(sel, p, resolve)

	var notes []string
	if warning := missingKeyWarning(p, baseURL, resolve); warning != "" {
		notes = append(notes, warning)
	} else if p.APIKeyEnv != "" {
		notes = append(notes, fmt.Sprintf("API key read from %s when strands runs.", p.APIKeyEnv))
	}
	if baseURL != "" {
		notes = append(notes, fmt.Sprintf("Base URL: %s", baseURL))
	}
	notes = append(notes, "Run 'strands' from any directory to use the configuration.")
	return Summary{ConfigPath: path, Notes: notes}, nil
}

func (strandsHarness) Remove(providerID string, modelKeys []string) (int, error) {
	removed, err := strands.Remove(providerID)
	if err != nil {
		return 0, err
	}
	if !removed {
		return 0, nil
	}
	return 1, nil
}

func (strandsHarness) State() (map[string]ProviderState, string, error) {
	states, err := strands.State()
	if err != nil {
		return nil, "", err
	}
	out := make(map[string]ProviderState, len(states))
	for id, st := range states {
		out[id] = ProviderState{ModelKeys: st.ModelKeys, BaseURL: st.BaseURL}
	}
	return out, "", nil
}

// RenderProviderConfig builds the wrapper Apply would and returns its bytes —
// the same bytes, minus the temp-file round-trip the docker backend's
// per-launch mount needs.
func (strandsHarness) RenderProviderConfig(p *catalog.Provider, sel spinloop.Selection, resolve func(string) string) ([]byte, error) {
	return strands.Render(sel, p, resolve)
}
