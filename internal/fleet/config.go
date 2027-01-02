// Package fleet observes a set of machines each running `spinloop daemon`: it
// parses the fleet.yaml naming them, resolves each node's bearer token, and
// calls the nodes' control APIs.
//
// The file names nodes and how to reach them; it never holds a secret. A node
// that needs a token names the environment variable holding it, resolved the
// way spinloop resolves every other secret — the process environment first, then
// a .env beside the file.
package fleet

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/opencode"
)

// SplitTag divides a tag named the way tags are named in a limit or an item —
// a key and a value joined by = — into its parts. A name with no =, or with an
// empty side, is not a tag.
func SplitTag(tag string) (key, value string, ok bool) {
	i := strings.Index(tag, "=")
	if i <= 0 || i == len(tag)-1 {
		return "", "", false
	}
	return tag[:i], tag[i+1:], true
}

// DefaultFile is the fleet file consulted when no --fleet is given, resolved
// from the working directory the way ./Spinloop is.
const DefaultFile = "fleet.yaml"

// ReservedNodeName is the node name a fleet file may not use: the name belongs
// to the fleet's gateway section, and `spinloop logs --node gateway` reads that
// gateway's logs, so a node wearing it would make the name mean two things.
const ReservedNodeName = "gateway"

// The kinds a node entry can name. The default is daemon; a node with no
// `kind:` is one. Each names how the fleet reaches and drives that node.
const (
	// KindDaemon is a machine running `spinloop daemon`, reached over its
	// control API. Addressed by its `host`.
	KindDaemon = "daemon"
	// KindCloud is an `spinloop cloud` node, driven through its cloud
	// control plane. Addressed by the cloud node name it carries.
	KindCloud = "cloud"
)

// Prefer is how routing ranks several nodes that could all serve a request.
// Which answer is right depends on the fleet, not on the code, so it is a
// setting rather than a decision.
type Prefer string

const (
	// PreferIdle takes the node inactive longest: work spreads, and a node
	// mid-request is the last one chosen because it is the least idle of
	// all. The default — piling onto a busy engine degrades a session
	// someone is already in, while over-spreading only costs a wake.
	PreferIdle Prefer = "idle"
	// PreferActive takes the most recently active node: sessions
	// consolidate onto one engine, leaving the rest free to be woken for
	// another model or left asleep.
	PreferActive Prefer = "active"
)

// ParsePrefer validates an activity preference from a file or a flag.
func ParsePrefer(s string) (Prefer, error) {
	switch Prefer(s) {
	case PreferIdle, PreferActive:
		return Prefer(s), nil
	}
	return "", fmt.Errorf("unknown preference %q: use %q or %q", s, PreferIdle, PreferActive)
}

// WakePolicy is whether routing may start an engine on a node that is not
// running one when no running node serves what is wanted. It sits in the fleet
// file beside prefer for the reason prefer does: it describes how this
// cluster is to be used — may work be started on its machines on demand, or
// only used where it is already running.
type WakePolicy string

const (
	// WakeOn starts an engine on an idle node when nothing is serving.
	WakeOn WakePolicy = "on"
	// WakeOff never starts one: a request nothing is serving fails, naming
	// the node that would have been woken and the command that would start it.
	WakeOff WakePolicy = "off"
)

// ParseWakePolicy validates a wake policy from a file.
func ParseWakePolicy(s string) (WakePolicy, error) {
	switch WakePolicy(s) {
	case WakeOn, WakeOff:
		return WakePolicy(s), nil
	}
	return "", fmt.Errorf("unknown wake policy %q: use %q or %q", s, WakeOn, WakeOff)
}

// Wakes reports whether routing may start an engine on a node that is not
// running one. A file that declares nothing wakes, as routing has always done.
func (c *Config) Wakes() bool {
	return c.WakePolicy != WakeOff
}

// NodeWakes reports whether routing may start an engine on entry specifically:
// entry's own wake setting when it names one, taking precedence over the
// fleet-wide policy; the fleet-wide policy otherwise. This is the check a
// candidate search makes per node — Wakes alone answers for a fleet that
// names no per-node override anywhere.
func (c *Config) NodeWakes(entry NodeConfig) bool {
	if entry.WakePolicy != "" {
		return entry.WakePolicy != WakeOff
	}
	return c.Wakes()
}

// AnyNodeWakes reports whether waking is allowed for at least one node in
// the fleet. A caller that pre-empts Wake with a friendlier refusal when
// nothing at all may be woken (naming the node whose config already matches,
// if one does) uses this to decide whether that pre-emption still applies —
// a fleet-wide `wake: off` no longer means nothing wakes, once one node's
// own setting overrides it.
func (c *Config) AnyNodeWakes() bool {
	for _, entry := range c.Nodes {
		if c.NodeWakes(entry) {
			return true
		}
	}
	return false
}

// Config is a parsed fleet.yaml: the nodes, plus where the file was read from
// (the directory whose .env supplies token values).
type Config struct {
	Nodes []NodeConfig `yaml:"nodes"`
	// Gateway names the address the fleet is served under by its gateway. A
	// launch routed through this file points the agent at the gateway rather
	// than at a node: the gateway has done the choosing, so routing contacts
	// no node and wakes none. It is a section rather than a node kind because
	// it is not a machine the fleet drives — it has no control API, and no
	// fleet operation but routing ever looks at it.
	Gateway *GatewayConfig `yaml:"gateway"`
	// Prefer ranks nodes that could all serve a request. It belongs to the
	// file rather than to a node because it describes how this cluster
	// should be used — spread the work, or consolidate it. Empty means
	// PreferIdle.
	Prefer Prefer `yaml:"prefer"`
	// WakePolicy is the fleet-wide wake policy: whether routing may start an
	// engine on a node that is not running one. Empty means WakeOn, as
	// routing has always done when the setting is absent.
	WakePolicy WakePolicy `yaml:"wake"`
	// APIKeyEnv names the environment variable holding the key this fleet's
	// cloud nodes require, shared by every one of them: a remote's engine is
	// always gated by its key, so a fleet of clouds can name the variable
	// once rather than on each node — a node's own EngineTokenEnv overrides
	// it. It is a remote-only default: a daemon gates on its own
	// EngineTokenEnv, and a fleet-wide key must not start gating an engine
	// that was never set up to accept one. As with every other secret in
	// this file, the value is never written here.
	APIKeyEnv string `yaml:"apiKeyEnv"`

	// Path is the file this was read from, and Dir its directory — the .env
	// beside it fills token references.
	Path string `yaml:"-"`
	Dir  string `yaml:"-"`

	// plane is this fleet's cached read of the control plane's inventory — its
	// record of which cloud nodes are deployed — with the instant it was read
	// and any failure that read met. In memory only, and bounded by a TTL, so
	// a fan-out over ten cloud nodes asks the plane once and a long-lived
	// process still notices a deployment a colleague made. See plane.go.
	//
	// It is a pointer so that narrowing a fleet shares the read with the fleet
	// it came from instead of paying for it again, and so a fleet assembled by
	// hand rather than loaded from a file works too: with no cache it simply
	// asks the plane each time.
	plane *planeInventory
	// engineKeys holds each cloud node's engine key as read from the plane.
	// A pointer for the same reasons as plane: narrowed fleets share it, and
	// a fleet built by hand, with none, reads the plane each time. See
	// engine_key.go.
	engineKeys *engineKeyCache
}

// planeInventory is one fleet's read of the plane's inventory, and the queue a
// fan-out waits behind while the first reader is still asking. A fleet's nodes
// are read from one goroutine each, all against a cold cache, and ten
// concurrent reads of the same answer is ten calls where the fleet needs one.
type planeInventory struct {
	mu  sync.Mutex
	at  time.Time
	inv *cloud.Inventory
	err error
}

// yamlHasAPISocket reports whether a node or any YAML merge/alias it contains
// names apiSocket. Looking only at direct mapping keys misses merged nulls and
// whole-node aliases, which would otherwise silently select TCP.
func yamlHasAPISocket(node *yaml.Node) bool {
	if node == nil {
		return false
	}
	if node.Kind == yaml.AliasNode {
		return yamlHasAPISocket(node.Alias)
	}
	if node.Kind == yaml.DocumentNode || node.Kind == yaml.SequenceNode {
		for _, child := range node.Content {
			if yamlHasAPISocket(child) {
				return true
			}
		}
		return false
	}
	if node.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if key.Value == "apiSocket" {
			return true
		}
		if key.Value == "<<" && yamlHasAPISocket(value) {
			return true
		}
	}
	return false
}

// UnmarshalYAML inspects the mapping keys as well as decoding the fields:
// yaml.v3 does not invoke a field's unmarshaler for a null value, but an
// explicit null apiSocket still counts as present and must be rejected during
// validation. APISocketPresent also lets programmatic callers use the original
// *string field without needing a separate presence flag.
func (n *NodeConfig) UnmarshalYAML(node *yaml.Node) error {
	type plainNodeConfig NodeConfig
	var decoded plainNodeConfig
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*n = NodeConfig(decoded)
	if yamlHasAPISocket(node) {
		n.APISocketPresent = true
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == "apiSocket" && node.Content[i+1].Tag == "!!null" {
			n.APISocket = nil
		}
	}
	return nil
}

func (n NodeConfig) hasAPISocket() bool {
	return n.APISocketPresent || n.APISocket != nil
}

// NodeConfig is one machine as the fleet file describes it. The live node the
// client talks to is a Node (see node.go); this is just the entry.
type NodeConfig struct {
	// Name identifies the node in output and to `fleet start|stop <node>`. For
	// a kind-cloud node it is also the name of the cloud node it drives
	// on the control plane the operator's credentials and region resolve — the
	// node is named at `spinloop cloud deploy`, so a cloud node has no
	// address to give, and no account, host or region either: the same file
	// serves anyone with credentials for that plane, which is why it is safe to
	// commit. Because the name is the node's key, it is constrained to a
	// node shape. See plane.go.
	// anyway, so nothing identifying a deployment is written into the fleet file.
	Name string `yaml:"name"`
	// Host is where the daemon answers — a LAN name, a tailscale name, or an
	// address. Reachability is the client's problem, not the file's.
	Host string `yaml:"host"`
	// Port is the daemon's control API port; zero means the daemon default.
	Port int `yaml:"port"`
	// APISocket optionally selects a filesystem Unix socket for the daemon
	// control API instead of host/port. It is machine-local and never changes
	// the host/port used for inference routing.
	APISocket        *string `yaml:"apiSocket,omitempty"`
	APISocketPresent bool    `yaml:"-"`
	// Kind is the node kind, defaulting to daemon.
	Kind string `yaml:"kind"`
	// TokenEnv names the environment variable holding this node's bearer
	// token. The token itself is never written here. Empty means the daemon
	// needs no token (a loopback-only daemon).
	TokenEnv string `yaml:"tokenEnv"`
	// EngineTokenEnv names the environment variable holding the key this
	// node's *engine* requires — a different credential from the daemon's
	// bearer token, and a node may need either, both, or neither. As with
	// TokenEnv, the value is never written here.
	EngineTokenEnv string `yaml:"engineTokenEnv"`
	// Engine overrides where this node's engine serves, for the setups a
	// daemon cannot describe: an engine behind a reverse proxy, a container
	// publishing it on a different port than it binds inside, a node
	// reached through a tunnel.
	Engine *EngineOverride `yaml:"engine"`
	// File names the Spinloop file that describes what this node runs —
	// what `spinloop fleet deploy` reads to deploy the cloud node behind
	// a kind: cloud node, and what `spinloop fleet start` reads to tell a
	// kind: daemon node's engine what to run. Resolved relative to the fleet
	// file's directory. Optional: a node's own Name is tried as a
	// registered `spinloop alias`, then as a same-named subdirectory
	// beside the fleet file, before either command gives up on it. Not
	// read by any other fleet command.
	File string `yaml:"file"`
	// InstanceType names the EC2 instance type a kind: cloud node's
	// instance launches as, read by `spinloop fleet deploy` into the
	// deploy config it derives. It is a property of a cloud node
	// only — a kind: daemon node's hardware is the operator's to choose, so
	// naming one there is a configuration error. Empty means the node
	// launches as the control plane's default type.
	InstanceType string `yaml:"instance-type"`
	// Tags is the operator's description of what work this node can take on
	// — capability, hardware, or anything else a dispatcher matches on. A
	// tag is a claim the file makes about the node: no node reads it, and it
	// never changes what the node's engine runs. Named key=value where tags
	// are named in a limit or an item; HasTag matches on that form.
	Tags map[string]string `yaml:"tags"`
	// WakePolicy overrides the fleet-wide wake policy for this node alone,
	// in the same `on`/`off` shape. Empty means the fleet-wide setting
	// decides for this node, as it always has. It exists because waking is
	// not free the same way on every node — a cloud node's wake
	// boots a cloud instance, unlike a local daemon's engine — so an
	// operator may want to decide one node's waking on its own terms rather
	// than through a single fleet-wide switch.
	WakePolicy WakePolicy `yaml:"wake,omitempty"`
}

// HasTag reports whether the node carries the tag named key=value. A name
// that is not shaped like a tag matches nothing.
func (n NodeConfig) HasTag(tag string) bool {
	key, value, ok := SplitTag(tag)
	if !ok {
		return false
	}
	return n.Tags[key] == value
}

// EngineOverride is a node's declared engine endpoint. Each field is optional
// and falls back independently to what routing would otherwise derive — the
// node's own host, and the port and path the daemon reports.
type EngineOverride struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
	Path string `yaml:"path"`
}

// GatewayTokenEnvVar is the environment variable the gateway server and the
// hosted factory supervisor read for the gateway's caller token.
const GatewayTokenEnvVar = "SPINLOOP_GATEWAY_API_TOKEN"

// DefaultGatewayTokenEnv is the fallback variable a gateway's token is
// resolved under when GatewayTokenEnvVar is not set and the fleet section names
// none — the standard OpenAI-compatible key variable.
const DefaultGatewayTokenEnv = "OPENAI_API_KEY"

// GatewayConfig is the fleet file's gateway section: the address the fleet is
// served under, and where the client's token for it lives. As with every other
// secret in this file, the token itself is never written here.
type GatewayConfig struct {
	// URL is the gateway's address. It carries a scheme, the way an endpoint
	// value does — the gateway is reached over HTTP, and a bare host names
	// nothing spinloop could dial.
	URL string `yaml:"url"`
	// TokenEnv names the environment variable holding the gateway's token.
	// Empty means DefaultGatewayTokenEnv.
	TokenEnv string `yaml:"tokenEnv"`
	// Name labels this gateway for a harness a launch configures with no
	// model of its own to name it by — see Label. Optional: it exists only
	// to read better than the address-derived default in a model picker.
	Name string `yaml:"name"`
}

// Label names this gateway for display and for keying a harness's provider
// entry when nothing else does: the section's own Name when set, otherwise
// the address's host — enough to tell two gateways apart in a picker without
// requiring every fleet file to name one explicitly.
func (g GatewayConfig) Label() string {
	if g.Name != "" {
		return g.Name
	}
	if u, err := url.Parse(g.URL); err == nil && u.Host != "" {
		return u.Host
	}
	return g.URL
}

// GatewayProviderKey is the provider key a gateway-routed selection is
// written under: "gateway-" plus the label slugified, so "localhost:4000"
// becomes "gateway-localhost-4000" and a hand-picked gateway.name reads
// almost verbatim. Every gateway a fleet might name gets its own key this
// way, rather than colliding under the catalogue's shared "openai-compatible"
// id. A gateway-routed launch and a factory dispatch against the same
// gateway derive the same key this way, and so write the same provider block.
func GatewayProviderKey(label string) string {
	if slug := slugify(label); slug != "" {
		return "gateway-" + slug
	}
	return "gateway"
}

// slugify lowercases s and collapses anything that is not a letter or digit
// into a single hyphen, trimming one from the end — enough to turn a gateway
// address or a hand-picked name into a safe provider-key segment.
func slugify(s string) string {
	var b strings.Builder
	lastHyphen := true // suppresses a leading hyphen
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			lastHyphen = false
			continue
		}
		if !lastHyphen {
			b.WriteByte('-')
			lastHyphen = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

// GatewaySection returns the file's gateway section, with its token variable
// defaulted, and whether the file names a gateway at all.
func (c *Config) GatewaySection() (GatewayConfig, bool) {
	if c.Gateway == nil {
		return GatewayConfig{}, false
	}
	gw := *c.Gateway
	if gw.TokenEnv == "" {
		gw.TokenEnv = DefaultGatewayTokenEnv
	}
	return gw, true
}

// BaseURL is the root of this node's control API.
func (n NodeConfig) BaseURL() string {
	return fmt.Sprintf("http://%s:%d", n.Host, n.port())
}

// port is the configured port, or the daemon's default.
func (n NodeConfig) port() int {
	if n.Port != 0 {
		return n.Port
	}
	return daemon.DefaultAPIPort
}

// Load reads and validates a fleet file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf(
				"no fleet at %s: create one listing your nodes, or name a target — --fleet <path> or SPINLOOP_FLEET for a file, --node <name> for a cloud node on the control plane", path)
		}
		return nil, err
	}
	if err := tagDuplicates(data); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if concurrencyDeclared(data) {
		return nil, fmt.Errorf(
			"%s: the fleet file declares a concurrency section: the limits bound work items, not nodes, "+
				"and the factory declares them in its factory.yaml (concurrency.total, concurrency.tags) — the fleet file no longer reads them", path)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	cfg.Path = path
	cfg.Dir = filepath.Dir(path)
	cfg.plane = &planeInventory{}
	cfg.engineKeys = newEngineKeyCache()
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &cfg, nil
}

// Resolve finds the fleet file: an explicit path when given, else
// ./fleet.yaml. The file must exist either way — every fleet command needs to
// know what the fleet is.
func Resolve(flagPath string) (*Config, error) {
	path := flagPath
	if path == "" {
		path = DefaultFile
	}
	return Load(path)
}

// ForCloudNode builds the fleet a `--node <name>` target names: one cloud
// node for the cloud node of that name on the plane this machine's credentials
// and region resolve. A cloud node and a one-node fleet file naming it
// describe the same thing — `fleet deploy` deploys under a node's own name,
// which is why every other fleet command can find one by name — so this is the
// same fleet, assembled from the plane rather than read from a file. Whoever
// deployed it, and from which machine, changes nothing about it.
//
// The name is checked here rather than at the socket, and existence is settled
// by the plane's inventory: a value that is not a plain identifier, and a name
// the plane does not hold, each fail naming the fix before any node is
// contacted. What the plane says about a name it does not hold is reported as
// itself — no stack, a rejected credential — rather than as a missing
// node.
//
// Path and Dir are deliberately empty. Dir feeds the adjacent-.env lookup that
// resolves a node's token reference, and a cloud node names none — it is
// reached through its control plane with the operator's own credentials — so
// nothing here reads either field. A fleet assembled this way carries none of
// the settings a fleet file supplies (preference, wake policy, gateway,
// a fleet-wide key), and takes each of their defaults; all of
// them describe how several nodes are used, which a fleet of one has no
// occasion for.
func ForCloudNode(ctx context.Context, name string) (*Config, error) {
	if !cloud.IsNodeName(name) {
		return nil, cloud.NotNodeName(name)
	}
	cfg := &Config{Nodes: []NodeConfig{{Name: name, Kind: KindCloud}}, plane: &planeInventory{}, engineKeys: newEngineKeyCache()}
	if err := cfg.requireCloudNode(ctx, name); err != nil {
		return nil, err
	}
	// The same validation a parsed file gets, so a fleet of one cannot reach a
	// command in a state a fleet file could not.
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// concurrencyDeclared walks the raw file for a top-level `concurrency` key,
// carrying values or none: the fleet file no longer reads the section at all,
// and a declared limit silently honoured by nothing would pace the run at
// nothing while the operator believes it is paced. The check runs over the
// raw mapping, so an empty declaration — `concurrency:` with nothing under
// it — is refused the same as a full one.
func concurrencyDeclared(data []byte) bool {
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil || raw == nil {
		return false // the typed parse reports what is wrong
	}
	_, ok := raw["concurrency"]
	return ok
}

// tagDuplicates walks the raw file for a node whose tags name one key twice.
// The typed parse would refuse the duplicate too, but its error names the key
// and the lines, not the node; the node is the thing the operator needs to
// find, so the check runs first, over the raw mapping, where the node's name
// is to hand.
func tagDuplicates(data []byte) error {
	var raw struct {
		Nodes []struct {
			Name string    `yaml:"name"`
			Tags yaml.Node `yaml:"tags"`
		} `yaml:"nodes"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil // the typed parse reports what is wrong
	}
	for _, n := range raw.Nodes {
		if n.Tags.Kind != yaml.MappingNode {
			continue
		}
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Tags.Content); i += 2 {
			key := n.Tags.Content[i].Value
			if seen[key] {
				return fmt.Errorf("node %q names the tag key %q more than once", n.Name, key)
			}
			seen[key] = true
		}
	}
	return nil
}

// validate checks what the file alone can decide: every node named and
// reachable in principle, names unique, kinds understood.
func (c *Config) validate() error {
	if len(c.Nodes) == 0 {
		return fmt.Errorf("no nodes: list at least one under `nodes:`")
	}
	if c.Prefer != "" {
		if _, err := ParsePrefer(string(c.Prefer)); err != nil {
			return err
		}
	}
	if c.WakePolicy != "" {
		if _, err := ParseWakePolicy(string(c.WakePolicy)); err != nil {
			return err
		}
	}
	if c.Gateway != nil {
		if c.Gateway.URL == "" {
			return fmt.Errorf("the gateway section names no url: name the gateway's address under `url:`")
		}
		// The section's url is an address spinloop dials over HTTP, so it
		// carries a scheme: a bare host names nothing it could reach.
		if !strings.Contains(c.Gateway.URL, "://") {
			return fmt.Errorf(
				"the gateway section's url %q has no scheme: give the gateway's full address, including http:// or https://",
				c.Gateway.URL)
		}
	}
	seen := map[string]bool{}
	for i := range c.Nodes {
		n := &c.Nodes[i]
		if n.Name == "" {
			return fmt.Errorf("node %d has no name", i+1)
		}
		if n.Name == ReservedNodeName {
			return fmt.Errorf(
				"node name %q is reserved: the name belongs to the fleet's gateway section, which `spinloop logs --node gateway` reads, so a node cannot wear it — give this node another name",
				n.Name)
		}
		if seen[n.Name] {
			return fmt.Errorf("duplicate node name %q", n.Name)
		}
		seen[n.Name] = true
		if n.Kind == "" {
			n.Kind = KindDaemon
		}
		if n.WakePolicy != "" {
			if _, err := ParseWakePolicy(string(n.WakePolicy)); err != nil {
				return fmt.Errorf("node %q: %w", n.Name, err)
			}
		}
		for key, value := range n.Tags {
			if key == "" || value == "" {
				return fmt.Errorf(
					"node %q has a tag with an empty key or value: a tag is a key and a value, both named",
					n.Name)
			}
		}
		switch n.Kind {
		case KindDaemon:
			if n.Host == "" {
				return fmt.Errorf("node %q has no host", n.Name)
			}
			if n.hasAPISocket() {
				raw := ""
				if n.APISocket != nil {
					raw = strings.TrimSpace(*n.APISocket)
				}
				if raw == "" {
					return fmt.Errorf("node %q has an empty apiSocket", n.Name)
				}
				if !filepath.IsAbs(raw) {
					if c.Dir == "" {
						return fmt.Errorf("node %q has a relative apiSocket but no fleet directory", n.Name)
					}
					raw = filepath.Join(c.Dir, raw)
				}
				if err := daemon.ValidateSocketPath(raw); err != nil {
					return fmt.Errorf("node %q: %w", n.Name, err)
				}
				if n.APISocket == nil {
					n.APISocket = new(string)
				}
				*n.APISocket = raw
			}
			if n.InstanceType != "" {
				return fmt.Errorf(
					"node %q is kind %q: instance-type names a cloud node's machine, and a daemon's hardware is the operator's to choose, not the fleet file's",
					n.Name, KindDaemon)
			}
		case KindCloud:
			if n.hasAPISocket() {
				return fmt.Errorf("node %q: apiSocket is only valid for kind daemon", n.Name)
			}
			// The node's name *is* the cloud node's name on the control plane,
			// so it must wear the plane's grammar; a name outside it could
			// never be one, and would send the fleet hunting for a node
			// nobody names that way.
			if !cloud.IsNodeName(n.Name) {
				return fmt.Errorf(
					"node %q is kind %q: %w", n.Name, KindCloud, cloud.NotNodeName(n.Name))
			}
			if n.InstanceType != "" && !cloud.IsInstanceType(n.InstanceType) {
				return fmt.Errorf(
					"node %q has instance-type %q, which is not shaped like an EC2 instance type (a family and size separated by a dot, e.g. g6e.xlarge)",
					n.Name, n.InstanceType)
			}
		default:
			return fmt.Errorf(
				"node %q has kind %q: supported kinds are %q and %q",
				n.Name, n.Kind, KindDaemon, KindCloud)
		}
	}
	return nil
}

// Node returns the file entry with this name.
func (c *Config) Node(name string) (NodeConfig, bool) {
	for _, n := range c.Nodes {
		if n.Name == name {
			return n, true
		}
	}
	return NodeConfig{}, false
}

// Only narrows the config to one named node, so a command that fans out by
// default can be pointed at a single machine without a second code path: the
// fan-out still runs, over a fleet of one. An unknown name fails here, naming
// what could have been typed, rather than at the socket.
func (c *Config) Only(name string) (*Config, error) {
	return c.OnlyNames([]string{name})
}

// OnlyNames narrows the config to several named nodes, in the order given,
// so a command that fans out by default can be pointed at exactly the nodes
// named rather than the whole fleet. An unknown name fails here, before any
// node is touched, naming what could have been typed.
func (c *Config) OnlyNames(names []string) (*Config, error) {
	nodes := make([]NodeConfig, 0, len(names))
	for _, name := range names {
		entry, ok := c.Node(name)
		if !ok {
			return nil, fmt.Errorf("no node %q in %s (known nodes: %s)",
				name, c.Path, strings.Join(c.Names(), ", "))
		}
		nodes = append(nodes, entry)
	}
	narrowed := *c
	narrowed.Nodes = nodes
	return &narrowed, nil
}

// Names lists the node names in file order, for error messages that tell the
// user what they could have typed.
func (c *Config) Names() []string {
	names := make([]string, 0, len(c.Nodes))
	for _, n := range c.Nodes {
		names = append(names, n.Name)
	}
	return names
}

// Token resolves a node's bearer token: the process environment first, then
// the .env beside the fleet file — the precedence spinloop uses everywhere, so
// an exported value wins and the .env only fills a gap. A node naming no
// variable needs no token. A node naming one that is set nowhere is a
// configuration error, reported against that node rather than surfacing later
// as an authentication failure.
func (c *Config) Token(n NodeConfig) (string, error) {
	return c.resolveTokenEnv(fmt.Sprintf("node %q", n.Name), n.TokenEnv)
}

// EngineToken resolves the key a node's engine requires, from the variable the
// node names. It is a different credential from the daemon's bearer token —
// one authorises driving the node, the other authorises using its engine — but
// it is referenced and resolved identically, so neither is ever written in the
// fleet file.
func (c *Config) EngineToken(n NodeConfig) (string, error) {
	return c.resolveTokenEnv(fmt.Sprintf("node %q", n.Name), n.EngineTokenEnv)
}

// CloudEngineToken resolves a cloud node's fallback key reference: the
// variable the node names when it names one, else the fleet-wide APIKeyEnv.
// The key a cloud node is reached with comes from the control plane first
// (see engine_key.go); this is what is used when the plane cannot be read, and
// what gateway startup checks when a reference is named. It returns an error
// when neither is named, or when the named variable is set nowhere.
func (c *Config) CloudEngineToken(n NodeConfig) (string, error) {
	name := n.EngineTokenEnv
	if name == "" {
		name = c.APIKeyEnv
	}
	if name == "" {
		return "", fmt.Errorf(
			"node %q is a cloud node, so its engine key must be set: name the variable holding it, in this node's `engineTokenEnv` or the file's fleet-wide `apiKeyEnv` (%s)",
			n.Name, c.Path)
	}
	return c.resolveTokenEnv(fmt.Sprintf("node %q", n.Name), name)
}

// GatewayToken resolves the gateway's bearer token from the named variable:
// the process environment first, then the .env beside the fleet file — the
// precedence spinloop uses everywhere, so an exported value wins and the .env
// only fills a gap.
func (c *Config) GatewayToken(name string) (string, error) {
	return c.resolveTokenEnv("the gateway", name)
}

// resolveTokenEnv reads one of the file's token references: the process
// environment first, then the .env beside the fleet file — the precedence
// spinloop uses everywhere, so an exported value wins and the .env only fills a
// gap. A reference naming no variable needs no token. One naming a variable
// that is set nowhere is a configuration error, reported against its owner
// rather than surfacing later as an authentication failure.
func (c *Config) resolveTokenEnv(who, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	if v := os.Getenv(name); v != "" {
		return v, nil
	}
	vars, err := opencode.ParseEnvFile(filepath.Join(c.Dir, ".env"))
	if err != nil {
		return "", err
	}
	if v := vars[name]; v != "" {
		return v, nil
	}
	return "", fmt.Errorf(
		"%s is not set (%s): export it, or put it in the .env beside %s",
		name, who, c.Path)
}
