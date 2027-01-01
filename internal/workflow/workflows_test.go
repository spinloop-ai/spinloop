package workflow

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestValidateDefinition(t *testing.T) {
	valid := Definition{Name: "design-build", Steps: []Step{
		{Name: "design", Prompt: "design it", Tags: []string{"gpu=a100"}},
		{Name: "prepare", Run: "printf ready > READY"},
		{Name: "review", Prompt: "review it"},
	}}
	if err := ValidateDefinition(valid); err != nil {
		t.Fatalf("a valid definition should pass: %v", err)
	}

	for _, test := range []struct {
		name string
		def  Definition
		want string
	}{
		{name: "missing name", def: Definition{Steps: []Step{{Name: "one", Prompt: "do"}}}, want: "no name"},
		{name: "no steps", def: Definition{Name: "empty"}, want: "no steps"},
		{name: "missing step name", def: Definition{Name: "bad", Steps: []Step{{Prompt: "do"}}}, want: "no name"},
		{name: "unsafe step name", def: Definition{Name: "bad", Steps: []Step{{Name: "a/b", Prompt: "do"}}}, want: "not safe"},
		{name: "missing input", def: Definition{Name: "bad", Steps: []Step{{Name: "one"}}}, want: "exactly one"},
		{name: "both inputs", def: Definition{Name: "bad", Steps: []Step{{Name: "one", Prompt: "do", Run: "echo do"}}}, want: "exactly one"},
		{name: "empty prompt", def: Definition{Name: "bad", Steps: []Step{{Name: "one", Prompt: ""}}}, want: "exactly one"},
		{name: "duplicate step", def: Definition{Name: "bad", Steps: []Step{{Name: "one", Prompt: "do"}, {Name: "one", Prompt: "again"}}}, want: "named twice"},
		{name: "bad tag", def: Definition{Name: "bad", Steps: []Step{{Name: "one", Prompt: "do", Tags: []string{"bad"}}}}, want: "key=value"},
		{name: "duplicate tag", def: Definition{Name: "bad", Steps: []Step{{Name: "one", Prompt: "do", Tags: []string{"gpu=a100", "gpu=h100"}}}}, want: "more than once"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateDefinition(test.def)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want an error containing %q", err, test.want)
			}
		})
	}
}

func TestStepDecodeUsesPromptRunAndRejectsLegacyField(t *testing.T) {
	var def Definition
	if err := yaml.Unmarshal([]byte("name: example\nsteps:\n  - name: agent\n    prompt: do\n  - name: shell\n    run: echo ok\n"), &def); err != nil {
		t.Fatal(err)
	}
	if err := ValidateDefinition(def); err != nil {
		t.Fatal(err)
	}
	if def.Steps[0].Prompt != "do" || def.Steps[1].Run != "echo ok" {
		t.Fatalf("decoded steps = %+v", def.Steps)
	}

	for _, input := range []string{
		"name: bad\nsteps:\n  - name: old\n    instructions: do\n",
		"name: bad\nsteps:\n  - name: old\n    prompt: \"\"\n",
	} {
		var invalid Definition
		err := yaml.Unmarshal([]byte(input), &invalid)
		if err == nil {
			err = ValidateDefinition(invalid)
		}
		if err == nil {
			t.Fatalf("invalid definition was accepted: %s", input)
		}
	}

	var step Step
	if err := json.Unmarshal([]byte(`{"name":"old","instructions":"do"}`), &step); err == nil || !strings.Contains(err.Error(), "old instructions") {
		t.Fatalf("legacy JSON step error = %v", err)
	}
}

func TestValidateNil(t *testing.T) {
	if err := Validate(nil); err != nil {
		t.Fatalf("nil definitions should remain valid: %v", err)
	}
}

func TestStepYAMLRejectsPerStepContext(t *testing.T) {
	for _, body := range []string{
		"name: one\nprompt: do\ncontext: [shared]\n",
		"- name: one\n  prompt: do\n  context: [shared]\n",
	} {
		var step Step
		if strings.HasPrefix(body, "-") {
			var steps []Step
			if err := yaml.Unmarshal([]byte(body), &steps); err == nil || !strings.Contains(err.Error(), "per-step context") {
				t.Fatalf("sequence context error = %v", err)
			}
			continue
		}
		if err := yaml.Unmarshal([]byte(body), &step); err == nil || !strings.Contains(err.Error(), "per-step context") {
			t.Fatalf("mapping context error = %v", err)
		}
	}
}

func TestDefinitionYAMLAllowsWorkflowContext(t *testing.T) {
	var def Definition
	body := "name: example\nsteps:\n  - name: one\n    prompt: do\ncontext: [shared]\n"
	if err := yaml.Unmarshal([]byte(body), &def); err != nil {
		t.Fatal(err)
	}
	def = def.ApplyContext()
	if len(def.Steps) != 1 || len(def.Steps[0].Context) != 1 || def.Steps[0].Context[0] != "shared" {
		t.Fatalf("workflow context was not applied: %#v", def)
	}
}
