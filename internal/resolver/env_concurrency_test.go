package resolver

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/config"
)

func TestResolveAliasConcurrentEnvironmentsAreIndependent(t *testing.T) {
	const (
		modelKey = "RESOLVER_CONCURRENT_MODEL"
		tagKey   = "RESOLVER_CONCURRENT_TAG"
		seedKey  = "RESOLVER_CONCURRENT_SEED"
	)
	// Empty process values are gaps for .env; TAG also verifies that ENV wins
	// over a non-empty process value without changing that process value.
	t.Setenv(modelKey, "")
	t.Setenv(tagKey, "process-tag")
	t.Setenv(seedKey, "")
	processBefore := map[string]string{modelKey: "", tagKey: "process-tag", seedKey: ""}

	registry := &config.File{}
	type aliasExpectation struct {
		model string
		tag   string
		seed  string
	}
	expectations := map[string]aliasExpectation{
		"alpha": {model: "dotenv-alpha/model", tag: "env-alpha", seed: "dotenv-alpha-seed"},
		"beta":  {model: "dotenv-beta/model", tag: "env-beta", seed: "dotenv-beta-seed"},
	}
	for alias := range expectations {
		dir := t.TempDir()
		writeResolverFile(t, filepath.Join(dir, ".env"), fmt.Sprintf(
			"%s=dotenv-%s/model\n%s=dotenv-%s-tag\n%s=dotenv-%s-seed\n",
			modelKey, alias, tagKey, alias, seedKey, alias))
		source := filepath.Join(dir, "Spinloop")
		writeResolverFile(t, source, fmt.Sprintf(`PROVIDER llamacpp
MODEL $%s
ENV %s=env-%s
PARAM tag = $%s
PARAM seed = $%s
`, modelKey, tagKey, alias, tagKey, seedKey))
		registry.SetAlias(alias, source)
	}

	resolver := &Resolver{loadConfig: func() (*config.File, error) { return registry, nil }}
	errCh := make(chan error, 1)
	report := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}

	done := make(chan struct{})
	var monitor sync.WaitGroup
	monitor.Add(1)
	go func() {
		defer monitor.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			for key, want := range processBefore {
				if got := os.Getenv(key); got != want {
					report(fmt.Errorf("process environment %s changed during resolution: got %q, want %q", key, got, want))
					return
				}
			}
			runtime.Gosched()
		}
	}()

	var workers sync.WaitGroup
	for alias, want := range expectations {
		workers.Add(1)
		go func(alias string, want aliasExpectation) {
			defer workers.Done()
			for range 20 {
				snapshot, err := resolver.ResolveAlias(alias)
				if err != nil {
					report(fmt.Errorf("resolving %s: %w", alias, err))
					return
				}
				if snapshot.DeployConfig.ModelID != want.model {
					report(fmt.Errorf("alias %s model = %q, want %q", alias, snapshot.DeployConfig.ModelID, want.model))
					return
				}
				args := strings.Join(snapshot.DeployConfig.ServeArgs, " ")
				if !strings.Contains(args, "--tag "+want.tag) || !strings.Contains(args, "--seed "+want.seed) {
					report(fmt.Errorf("alias %s args = %q, want tag %q and seed %q", alias, args, want.tag, want.seed))
					return
				}
			}
		}(alias, want)
	}
	workers.Wait()
	close(done)
	monitor.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	for key, want := range processBefore {
		if got := os.Getenv(key); got != want {
			t.Errorf("process environment %s after resolution = %q, want %q", key, got, want)
		}
	}
}
