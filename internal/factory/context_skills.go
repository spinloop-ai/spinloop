package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/factorycontext"
	"github.com/spinloop-ai/spinloop/internal/strands"
)

var agentSkillNamePattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// contextSkillEnvironment selects the Strands harness's workspace skill
// directory for this launch. Other harnesses use their own discovery and do
// not need the variable. The relative path is intentional: bare, Docker and
// Fargate all start with the attempt workspace as their working directory.
func contextSkillEnvironment(harnessName string, manifest *ContextManifest) []string {
	if harnessName != "strands" || manifest == nil {
		return nil
	}
	for _, item := range manifest.Items {
		if item.Kind == ContextSkillKind && len(item.Skills) > 0 {
			return []string{strands.SkillsDirEnv + "=.agents/skills"}
		}
	}
	return nil
}

// addContextSkillInstructions applies the launch-scoped skill adapter to the
// final prompt argument shared by the factory's one-shot harness forms.
func addContextSkillInstructions(args []string, workspaceDir string, manifest *ContextManifest) ([]string, error) {
	if manifest == nil || len(manifest.Items) == 0 {
		return args, nil
	}
	var additions []string
	for _, item := range manifest.Items {
		if item.Kind != ContextSkillKind {
			continue
		}
		for _, skill := range item.Skills {
			path := filepath.Join(workspaceDir, ".agents", "skills", skill.Name, "SKILL.md")
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("reading skill %q: %w", skill.Name, err)
			}
			validated, err := factorycontext.ValidateSkill(filepath.Dir(path))
			if err != nil {
				return nil, fmt.Errorf("skill %q: %w", skill.Name, err)
			}
			if validated.Name != skill.Name {
				return nil, fmt.Errorf("skill %q: SKILL.md name %q does not match directory", skill.Name, validated.Name)
			}
			additions = append(additions, string(data))
		}
	}
	if len(additions) == 0 {
		return args, nil
	}
	if len(args) == 0 {
		return nil, fmt.Errorf("the harness has no prompt argument for context skills")
	}
	out := append([]string(nil), args...)
	out[len(out)-1] = out[len(out)-1] + "\n\n" + strings.Join(additions, "\n\n")
	return out, nil
}
