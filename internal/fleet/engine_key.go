package fleet

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/spinloop-ai/spinloop/internal/cloud"
)

// A cloud node's engine is started by the control plane with the key the plane
// stores for that node, so the plane's copy is the key the engine accepts. Each
// node has its own, generated at deploy unless one is supplied, so no single
// variable can stand in for a fleet of them. The fleet file's references —
// a node's engineTokenEnv, else the file's apiKeyEnv — are used only when the
// plane's env endpoint cannot be read.

// cloudEnvTimeout bounds one read of a node's key from the plane's env
// endpoint, so a plane that does not answer delays a request rather than
// holding it indefinitely.
const cloudEnvTimeout = 30 * time.Second

// CloudEnvFn reads a cloud node's base URL and key from the plane's env
// endpoint. A variable so tests can count or fail the call.
var CloudEnvFn = cloud.Env

// engineKeyCache holds each cloud node's key as last read from the plane, by
// node name, in memory only. It has no expiry: a key that has changed shows up
// as a 401 from the engine, and RefreshCloudEngineKey replaces the entry.
type engineKeyCache struct {
	mu   sync.Mutex
	keys map[string]string
}

func newEngineKeyCache() *engineKeyCache {
	return &engineKeyCache{keys: map[string]string{}}
}

func (k *engineKeyCache) get(name string) (string, bool) {
	if k == nil {
		return "", false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.keys[name]
	return v, ok
}

func (k *engineKeyCache) put(name, key string) {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.keys[name] = key
}

// CloudEngineKeyReference returns the name of the variable a cloud node's key
// falls back to: the node's own engineTokenEnv, else the file's apiKeyEnv.
// Empty means neither is named, which is valid: the key then comes from the
// plane alone.
func (c *Config) CloudEngineKeyReference(n NodeConfig) string {
	if n.EngineTokenEnv != "" {
		return n.EngineTokenEnv
	}
	return c.APIKeyEnv
}

// cloudEngineKey returns the key a cloud node's engine accepts, and whether it
// came from the plane. With fresh false a key already read from the plane is
// returned from the cache; with fresh true the plane is read again and the
// cache entry replaced.
//
// When the plane's read fails, the node's reference is resolved instead. A
// reference that is named but set nowhere is reported naming the variable;
// with no reference named, the error names the node, the plane's failure, and
// the two places a reference can be named.
func (c *Config) cloudEngineKey(ctx context.Context, n NodeConfig, fresh bool) (string, bool, error) {
	if !fresh {
		if key, ok := c.engineKeys.get(n.Name); ok {
			return key, true, nil
		}
	}
	key, planeErr := c.readPlaneKey(ctx, n.Name)
	if planeErr == nil {
		c.engineKeys.put(n.Name, key)
		return key, true, nil
	}
	if ref := c.CloudEngineKeyReference(n); ref != "" {
		key, err := c.resolveTokenEnv(fmt.Sprintf("node %q", n.Name), ref)
		return key, false, err
	}
	return "", false, fmt.Errorf(
		"could not read cloud node %q's engine key from the control plane: %v\n"+
			"Fix the plane read, or name a variable holding the key in this node's `engineTokenEnv` or the fleet-wide `apiKeyEnv` (%s)",
		n.Name, planeErr, c.Path)
}

// readPlaneKey reads one node's key from the plane's env endpoint. A reply
// with no key is a failure: the engine is always gated.
func (c *Config) readPlaneKey(ctx context.Context, name string) (string, error) {
	cfg, err := c.planeConfig(ctx, name)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, cloudEnvTimeout)
	defer cancel()
	resp, err := CloudEnvFn(ctx, cfg)
	if err != nil {
		return "", err
	}
	if resp.APIKey == "" {
		return "", fmt.Errorf("the plane returned no key for %q", name)
	}
	return resp.APIKey, nil
}

// RefreshCloudEngineKey reads a cloud node's key from the plane again,
// replacing the cached copy. It returns an error when the plane cannot be read,
// and never falls back to the fleet file's references: it is called after the
// engine has refused a key, so only the plane's current value is of use.
func (c *Config) RefreshCloudEngineKey(ctx context.Context, n NodeConfig) (string, error) {
	key, err := c.readPlaneKey(ctx, n.Name)
	if err != nil {
		return "", err
	}
	c.engineKeys.put(n.Name, key)
	return key, nil
}
