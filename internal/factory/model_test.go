package factory

import (
	"os"
	"strings"
	"testing"
)

func TestModelRules_Resolve(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rules    ModelRules
		model    string
		want     string
		wantWarn bool
		wantErr  bool
	}{
		{"the item's own name stands", ModelRules{Default: "d"}, "i", "i", false, false},
		{"default stands where the item is silent", ModelRules{Default: "d"}, "", "d", false, false},
		{"nothing names one and the run is refused", ModelRules{}, "", "", false, true},
		{"the harness speaks the default, not the item", ModelRules{Default: "d", IgnoresItemModels: true}, "i", "d", true, false},
		{"the harness substitution is silent when the item agrees", ModelRules{Default: "d", IgnoresItemModels: true}, "d", "d", false, false},
		{"the harness follows the default where the item is silent", ModelRules{Default: "d", IgnoresItemModels: true}, "", "d", false, false},
		{"no default and no item model means the run is refused", ModelRules{IgnoresItemModels: true}, "", "", false, true},
		{"a backend that cannot say the harness's name is refused", ModelRules{IgnoresItemModels: true}, "i", "i", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := Item{ID: "a", Model: tc.model}
			warn, err := tc.rules.resolve(&it)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want a refusal")
				}
				for _, want := range []string{"a", "model"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the refusal should name %q, got %v", want, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if it.Model != tc.want {
				t.Errorf("model = %q, want %q", it.Model, tc.want)
			}
			if (warn != "") != tc.wantWarn {
				t.Errorf("warn = %q; want warned: %v", warn, tc.wantWarn)
			}
			if tc.wantWarn {
				for _, want := range []string{"a", "i", "d", "factory.yaml"} {
					if !strings.Contains(warn, want) {
						t.Errorf("the warning should name %q, got %q", want, warn)
					}
				}
			}
		})
	}
}

// The run resolves the backlog through factory.yaml's default at intake:
// the items the run holds speak the effective model, and the file the
// run rewrites keeps the model-less item model-less — a default a later
// run sets can still take it.
func TestWorkList_DefaultModelResolvesAtIntake(t *testing.T) {
	content := itemsFile(itemSpec{id: "a", dir: t.TempDir(), noModel: true}, itemSpec{id: "b", dir: t.TempDir(), model: "mine"})
	wl, _, path := testWorkList(t, content, nil)
	if _, err := wl.WithModelRules(ModelRules{Default: "d"}); err != nil {
		t.Fatalf("WithModelRules: %v", err)
	}
	list := wl.List()
	if list[0].Model != "d" {
		t.Errorf("the silent item should speak the run's default, got %q", list[0].Model)
	}
	if list[1].Model != "mine" {
		t.Errorf("an item that names its own model is its own, got %q", list[1].Model)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(onDisk), "model: d") {
		t.Errorf("the file must not learn the default it was resolved by:\n%s", onDisk)
	}
	// The file's rewrites carry the authored words, default notwithstanding.
	if err := wl.SetPriority("a", 2); err != nil {
		t.Fatalf("SetPriority: %v", err)
	}
	onDisk, _ = os.ReadFile(path)
	if strings.Contains(string(onDisk), "model: d") {
		t.Errorf("a priority rewrite leaked the default:\n%s", onDisk)
	}
	// An added item may name none either: the file keeps the silence.
	if err := wl.Add(Item{ID: "c", Instructions: "do", Dir: t.TempDir()}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	list = wl.List()
	if list[2].Model != "d" {
		t.Errorf("the added item should run the default, got %q", list[2].Model)
	}
	onDisk, _ = os.ReadFile(path)
	if strings.Contains(string(onDisk), "model: d") {
		t.Errorf("the add leaked the default into the file:\n%s", onDisk)
	}
}

// A backend whose harness speaks one baked name replaces an item's, and
// says so; an item that asks for the same name is not worth a word.
func TestWorkList_HarnessBackendReplacesItemModels(t *testing.T) {
	content := itemsFile(itemSpec{id: "a", dir: t.TempDir(), model: "mine"}, itemSpec{id: "b", dir: t.TempDir(), model: "d"})
	wl, _, _ := testWorkList(t, content, nil)
	if _, err := wl.WithModelRules(ModelRules{Default: "d", IgnoresItemModels: true}); err != nil {
		t.Fatalf("WithModelRules: %v", err)
	}
	for _, view := range wl.List() {
		if view.Model != "d" {
			t.Errorf("item %q runs on %q; the harness speaks only d", view.ID, view.Model)
		}
	}
}

// A model neither the item nor the file names is refused at the run's
// gate, and a harness whose name nobody says is refused too: both
// refusals name the place the operator fixes.
func TestWorkList_ResolveRefusesWhatNoOneNamed(t *testing.T) {
	wl, _, _ := testWorkList(t, itemsFile(itemSpec{id: "a", dir: t.TempDir(), noModel: true}), nil)
	_, err := wl.WithModelRules(ModelRules{})
	if err == nil || !strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), "factory.yaml") {
		t.Fatalf("the silent item should be refused naming the file and its id, got %v", err)
	}

	wl2, _, _ := testWorkList(t, itemsFile(itemSpec{id: "a", dir: t.TempDir(), model: "mine"}), nil)
	_, err = wl2.WithModelRules(ModelRules{IgnoresItemModels: true})
	if err == nil || !strings.Contains(err.Error(), "factory.yaml") {
		t.Fatalf("a backend with no word on the harness model should be refused naming factory.yaml, got %v", err)
	}

	wl3, _, _ := testWorkList(t, itemsFile(itemSpec{id: "a", dir: t.TempDir(), model: "mine"}), nil)
	if err := wl3.Add(Item{ID: "c", Instructions: "do", Dir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("an added item naming no model in a default-less run should be refused, got %v", err)
	}
}
