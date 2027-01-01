// The model an item runs against is authored two ways and resolved one:
// the item names its own, or the run's factory.yaml names the default;
// the resolution picks the effective model once per item at every point
// the backlog changes, so dispatch, admission and the board all speak
// one name — while the items file keeps the model-less item model-less,
// still following the default a later run sets.
package factory

import "fmt"

// ModelRules is the run's side of the model: factory.yaml's default,
// and whether the dispatch backend can speak a model an item names.
// Under bare and docker the launched agent asks for the item's own
// name, so item models are respected — and the zero value of these
// rules says exactly that, so a run that never speaks of rules keeps
// the item's word. Under agentcore the deployed harness asks for the
// model it was deployed with — whatever else an item says, the
// inference flows on the harness's name — so there the default
// replaces an item's, and a substitution is warned, never silent.
type ModelRules struct {
	// Default is factory.yaml's `model:`, empty where the file sets
	// none.
	Default string
	// IgnoresItemModels is true for the agentcore backend, whose
	// harness carries its own model; false (the zero) elsewhere.
	IgnoresItemModels bool
}

// resolve answers one item's effective model as the run will work it:
// the warning is what the terminal should hear when the answer did not
// come from the item's own words, and an error is an item the run
// cannot work for want of a name — one the operator can fix at either
// of the two places it might have been written.
// ValidateHostedModels applies the same intake rule as the foreground run to
// every staged item. It is used by hosted deployment and supervisor startup so
// a model-less item cannot deploy successfully and fail only on a cold start.
func ValidateHostedModels(items []Item, defaultModel string) error {
	return ValidateHostedModelsWithRules(items, ModelRules{Default: defaultModel})
}

// ValidateHostedModelsWithRules applies the backend's actual model contract.
// In particular, AgentCore ignores item-specific model names and therefore
// needs a deployed default even when every item happens to name one.
func ValidateHostedModelsWithRules(items []Item, rules ModelRules) error {
	for i := range items {
		item := items[i]
		if _, err := rules.resolve(&item); err != nil {
			return err
		}
	}
	return nil
}

func (r ModelRules) resolve(it *Item) (warn string, err error) {
	if r.IgnoresItemModels && r.Default == "" {
		// The harness asks for the one name it was deployed with, and
		// nothing in the run says which that is. Guessing from an item
		// is a silent misroute waiting to happen: refuse, naming the
		// one place that knows.
		return "", fmt.Errorf("the agentcore backend asks for the model the harness was deployed with, and factory.yaml sets none: set model in factory.yaml to that model")
	}
	switch {
	case it.Model != "" && !r.IgnoresItemModels:
		return "", nil // the item's own name stands
	case it.Model != "":
		if it.Model == r.Default {
			return "", nil // a substitution identical to the item's own — not worth a word
		}
		warn = fmt.Sprintf("item %q names model %s, which the deployed harness does not speak: the model set in factory.yaml, %s, is used instead", it.ID, it.Model, r.Default)
		it.Model = r.Default
		return warn, nil
	case r.Default != "":
		it.Model = r.Default // inherited: the point of the default, said by the board rather than the log
		return "", nil
	default:
		return "", fmt.Errorf("item %q has no model: name one on the item, or set model in factory.yaml as the run's default", it.ID)
	}
}
