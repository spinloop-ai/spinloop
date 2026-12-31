package workflow

import (
	"strings"
	"testing"
)

func TestValidateDefinition(t *testing.T) {
	valid := Definition{Name: "design-build", Steps: []Step{
		{Name: "design", Instructions: "design it", Tags: []string{"gpu=a100"}},
		{Name: "review", Instructions: "review it"},
	}}
	if err := ValidateDefinition(valid); err != nil {
		t.Fatalf("a valid definition should pass: %v", err)
	}

	for _, test := range []struct {
		name string
		def  Definition
		want string
	}{
		{name: "missing name", def: Definition{Steps: []Step{{Name: "one", Instructions: "do"}}}, want: "no name"},
		{name: "no steps", def: Definition{Name: "empty"}, want: "no steps"},
		{name: "missing step name", def: Definition{Name: "bad", Steps: []Step{{Instructions: "do"}}}, want: "no name"},
		{name: "unsafe step name", def: Definition{Name: "bad", Steps: []Step{{Name: "a/b", Instructions: "do"}}}, want: "not safe"},
		{name: "missing instructions", def: Definition{Name: "bad", Steps: []Step{{Name: "one"}}}, want: "no instructions"},
		{name: "duplicate step", def: Definition{Name: "bad", Steps: []Step{{Name: "one", Instructions: "do"}, {Name: "one", Instructions: "again"}}}, want: "named twice"},
		{name: "bad tag", def: Definition{Name: "bad", Steps: []Step{{Name: "one", Instructions: "do", Tags: []string{"bad"}}}}, want: "key=value"},
		{name: "duplicate tag", def: Definition{Name: "bad", Steps: []Step{{Name: "one", Instructions: "do", Tags: []string{"gpu=a100", "gpu=h100"}}}}, want: "more than once"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateDefinition(test.def)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want an error containing %q", err, test.want)
			}
		})
	}
}

func TestValidateNil(t *testing.T) {
	if err := Validate(nil); err != nil {
		t.Fatalf("nil definitions should remain valid: %v", err)
	}
}
