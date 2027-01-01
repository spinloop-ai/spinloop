package factory

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/harness"
	"github.com/spinloop-ai/spinloop/internal/strands"
)

func TestForegroundFargateStrandsReceivesContextSkillsEnvironment(t *testing.T) {
	t.Setenv("SPINLOOP_CONFIG_DIR", t.TempDir())
	h, ok := harness.Lookup("strands")
	if !ok {
		t.Fatal("strands should be registered")
	}
	launcher, fake, work := newFargateTestLauncher(t)
	launcher.h = h
	item := fargateTestItem(t, work, "a")
	item.Context = contextDispatchManifest(t)
	if _, _, err := launcher.Launch(item, filepath.Join(work, "a.log")); err != nil {
		t.Fatal(err)
	}
	if len(fake.runInputs) != 1 {
		t.Fatalf("RunTask calls = %d, want 1", len(fake.runInputs))
	}
	env := fargateTestEnvironment(t, fake.runInputs[0])
	if got := env[strands.SkillsDirEnv]; got != ".agents/skills" {
		t.Fatalf("%s = %q, want .agents/skills; environment = %+v", strands.SkillsDirEnv, got, env)
	}
}

func TestHostedFargateStrandsReceivesEffectiveContextSkillsEnvironment(t *testing.T) {
	t.Setenv("SPINLOOP_CONFIG_DIR", t.TempDir())
	t.Setenv("SPINLOOP_FACTORY_GATEWAY_URL", "http://gateway:4000")
	t.Setenv("SPINLOOP_FACTORY_GATEWAY_TOKEN", "token")
	t.Setenv(FargateItemRootEnv, t.TempDir())
	manifest := contextDispatchManifest(t)
	resolver := fakeContextResolver{manifest: manifest}
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first", Context: []string{"repo", "skills"}},
	}}
	item := Item{ID: "a", Workflow: "wf", Dir: "./a", Model: "org/model"}
	intent, err := hostedNextDispatchForWorkflow("ns", item, nil, workflows, "", resolver)
	if err != nil {
		t.Fatal(err)
	}
	if intent == nil {
		t.Fatal("no hosted intent")
	}
	spec, err := fargateSpecForIntent(FactoryConfig{Harness: "strands", Model: "org/model"}, workflows, *intent, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(spec.Environment, strands.SkillsDirEnv+"=.agents/skills") {
		t.Fatalf("hosted Strands environment = %v, want %s", spec.Environment, strands.SkillsDirEnv+"=.agents/skills")
	}
	if _, err := os.Stat(filepath.Join(spec.ConfigDir, "agent.ts")); err != nil {
		t.Fatalf("Strands wrapper was not rendered: %v", err)
	}
}
