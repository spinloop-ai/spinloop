package factory

import (
	"context"
	"log/slog"
	"time"
)

// stopGrace is how long a clean interrupt gives a stopped agent to end
// before it is killed hard. A variable so tests do not wait.
var stopGrace = 5 * time.Second

// tickInterval is how often the loop checks the gateway and re-reads the
// items file. A variable so tests do not wait.
var tickInterval = 2 * time.Second

// Config is what the loop runs on: the gateway it names in its failures,
// the backlog it works, the gateway's health it checks, the limits its
// items are admitted under, and the launcher that starts an admitted
// item's harness.
type Config struct {
	Gateway string
	// ItemsPath is where the loop opens the file state when it is given
	// no WorkList — the command's path. Ignored when WorkList stands.
	ItemsPath string
	// Health is the run's one contact with the fleet: whether the gateway
	// it dispatches to answers. Checked before the first pass and on each
	// pass after. A failure degrades the run rather than ending it — see
	// Run.
	Health Health
	// GatewayPatience bounds how long a degraded run waits for the
	// gateway, at startup included: where the outage outlasts it, the run
	// ends the clean way, naming the gateway and its silence. Zero waits
	// indefinitely.
	GatewayPatience time.Duration
	// Concurrency is the pace the run works its backlog at — factory.yaml's
	// limits, with the --concurrency flag's total resolved over them. Nil
	// means no declared limit, and items are admitted without a bound.
	Concurrency *Concurrency
	Dispatcher  Launcher
	// Workflows are the workflows.yaml definitions, validated when
	// the command starts and held for the run: an item naming one runs its
	// steps. Only read where the command did not pass its own WorkList —
	// the command passes the one its handler acts on, with the same
	// definitions already in it.
	Workflows       map[string][]WorkflowStep
	ContextResolver ContextResolver
	// Tick is how often the loop checks the gateway and re-reads the items
	// file; zero takes the default.
	Tick time.Duration
	// Log receives the loop's lines; nil discards them.
	Log *slog.Logger
	// WorkList is the shared work list the run acts on; nil opens one from
	// ItemsPath — the store beside it, the items, the records — and Run
	// closes it as it ends. Where the command serves the work list API, it
	// passes the one its handler acts on, so the run and the API share it,
	// and the command closes it, after the server has gone down.
	WorkList *WorkList
	// ModelRules are the run's model rules — factory.yaml's default and
	// what the backend can speak per item — applied where Run opens the
	// work list itself. Where the command passes its own, it applies the
	// rules to it before handing it over.
	ModelRules ModelRules
	// DefaultWorkflow is factory.yaml's workflow.default, used when Run
	// opens the work list itself. A command-supplied WorkList carries its
	// own resolved default instead.
	DefaultWorkflow string
}

// result is one finished child, reported by its wait.
type result struct {
	id     string
	flight *flight
	err    error
}

// Run works the items file's backlog at the run's own declared pace, until
// the context ends. It is the whole lifecycle: the state it keeps beside
// the items file, the lock that keeps a second factory off the file,
// admission under the limits the run's own config declares, and the clean
// interrupt that stops its agents and re-queues their items. A gateway that
// stops answering — at startup or on a pass — degrades the run rather than
// ending it: admission pauses with a warning naming the gateway, the
// running agents are left alone, and admission resumes by itself when the
// gateway answers. Where GatewayPatience is declared and the outage
// outlasts it, the run ends the clean way instead, naming the gateway and
// its silence; the items are safe in the file and the state, and a
// restarted run picks them up.
func Run(ctx context.Context, cfg Config) error {
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	wl := cfg.WorkList
	if wl != nil && cfg.ContextResolver != nil {
		wl = wl.WithContextResolver(cfg.ContextResolver)
	}
	if wl == nil {
		backlog := &fileBacklog{path: cfg.ItemsPath, defaultWorkflow: cfg.DefaultWorkflow}
		store, err := OpenStore(cfg.ItemsPath)
		if err != nil {
			return err
		}
		wl, err = NewWorkList(backlog, store, cfg.Dispatcher, cfg.Gateway, cfg.Workflows, log, cfg.ContextResolver)
		if err != nil {
			return err
		}
		wl = wl.WithContextResolver(cfg.ContextResolver)
		if wl, err = wl.WithDefaultWorkflow(cfg.DefaultWorkflow); err != nil {
			return err
		}
		if wl, err = wl.WithModelRules(cfg.ModelRules); err != nil {
			return err
		}
		defer wl.Close()
	}
	return wl.run(ctx, cfg)
}
