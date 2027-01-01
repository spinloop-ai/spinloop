package factorycontext

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkillDefinition(t *testing.T, dir, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func makeSkill(t *testing.T, root, directory, name, description string) string {
	t.Helper()
	return writeSkillDefinition(t, filepath.Join(root, directory), fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\nUse this skill for the task.\n", name, description))
}

func TestDiscoverSkillsImplicitBundleAndCopy(t *testing.T) {
	repo := t.TempDir()
	alpha := makeSkill(t, repo, "skills/alpha", "alpha", "Alpha skill")
	beta := makeSkill(t, repo, "skills/beta", "beta", "Beta skill")
	if err := os.MkdirAll(filepath.Join(beta, "references"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(beta, "references", "extra.txt"), []byte("complete bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "skills", "README.md"), []byte("bundle documentation"), 0o600); err != nil {
		t.Fatal(err)
	}

	source, err := ParseSkillSource("owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	skills, err := DiscoverSkills(repo, source)
	if err != nil {
		t.Fatal(err)
	}
	if len(skills) != 2 || skills[0].Name != "alpha" || skills[1].Name != "beta" {
		t.Fatalf("discovered skills = %+v", skills)
	}
	if skills[0].Description != "Alpha skill" || skills[0].Dir != alpha {
		t.Fatalf("alpha skill = %+v", skills[0])
	}

	destination := filepath.Join(t.TempDir(), "workspace", ".agents", "skills")
	if err := CopySkills(skills, destination); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(destination, "alpha", "SKILL.md"),
		filepath.Join(destination, "beta", "SKILL.md"),
		filepath.Join(destination, "beta", "references", "extra.txt"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("copied file %s: %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(destination, "README.md")); !os.IsNotExist(err) {
		t.Fatalf("bundle root file was copied as a skill: %v", err)
	}
}

func TestDiscoverSkillsExplicitPathSelectsOneSkill(t *testing.T) {
	repo := t.TempDir()
	dir := makeSkill(t, repo, "some-path/more-path", "more-path", "Explicit skill")
	source, err := ParseSkillSource("owner/repo/some-path/more-path")
	if err != nil {
		t.Fatal(err)
	}
	skills, err := DiscoverSkills(repo, source)
	if err != nil {
		t.Fatal(err)
	}
	if len(skills) != 1 || skills[0].Name != "more-path" || skills[0].Dir != dir {
		t.Fatalf("explicit discovery = %+v", skills)
	}
	destination := filepath.Join(t.TempDir(), "skills")
	if err := CopySkillDirectory(dir, destination); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(destination, "more-path", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverSkillsRejectsMissingDefinitions(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "missing"), 0o700); err != nil {
		t.Fatal(err)
	}
	explicit, err := ParseSkillSource("owner/repo/missing")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DiscoverSkills(repo, explicit); err == nil || !strings.Contains(err.Error(), "SKILL.md") {
		t.Fatalf("explicit missing definition error = %v", err)
	}

	if err := os.MkdirAll(filepath.Join(repo, "skills", "broken"), 0o700); err != nil {
		t.Fatal(err)
	}
	implicit, err := ParseSkillSource("owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DiscoverSkills(repo, implicit); err == nil || !strings.Contains(err.Error(), "broken") || !strings.Contains(err.Error(), "SKILL.md") {
		t.Fatalf("implicit missing definition error = %v", err)
	}
}

func TestValidateSkillRejectsInvalidFrontmatter(t *testing.T) {
	longName := strings.Repeat("a", 65)
	longDescription := strings.Repeat("x", 1025)
	longCompatibility := strings.Repeat("x", 501)
	unicodeDescription := strings.Repeat("😀", 513)
	for _, test := range []struct {
		name      string
		directory string
		body      string
		want      string
	}{
		{name: "no frontmatter", directory: "skill", body: "name: skill\n", want: "frontmatter"},
		{name: "no closing delimiter", directory: "skill", body: "---\nname: skill\ndescription: test\n", want: "closing"},
		{name: "missing name", directory: "skill", body: "---\ndescription: test\n---\n", want: "name"},
		{name: "missing description", directory: "skill", body: "---\nname: skill\n---\n", want: "description"},
		{name: "blank description", directory: "skill", body: "---\nname: skill\ndescription: ' '\n---\n", want: "description"},
		{name: "uppercase name", directory: "Bad", body: "---\nname: Bad\ndescription: test\n---\n", want: "name"},
		{name: "leading hyphen", directory: "-bad", body: "---\nname: -bad\ndescription: test\n---\n", want: "name"},
		{name: "trailing hyphen", directory: "bad-", body: "---\nname: bad-\ndescription: test\n---\n", want: "name"},
		{name: "consecutive hyphens", directory: "bad--name", body: "---\nname: bad--name\ndescription: test\n---\n", want: "name"},
		{name: "underscore", directory: "bad_name", body: "---\nname: bad_name\ndescription: test\n---\n", want: "name"},
		{name: "too long name", directory: longName, body: fmt.Sprintf("---\nname: %s\ndescription: test\n---\n", longName), want: "64"},
		{name: "directory mismatch", directory: "actual", body: "---\nname: other\ndescription: test\n---\n", want: "parent directory"},
		{name: "too long description", directory: "skill", body: fmt.Sprintf("---\nname: skill\ndescription: %s\n---\n", longDescription), want: "1024"},
		{name: "malformed YAML", directory: "skill", body: "---\nname: [skill\ndescription: test\n---\n", want: "frontmatter"},
		{name: "numeric name", directory: "123", body: "---\nname: 123\ndescription: test\n---\n", want: "string"},
		{name: "numeric description", directory: "skill", body: "---\nname: skill\ndescription: 123\n---\n", want: "string"},
		{name: "sequence description", directory: "skill", body: "---\nname: skill\ndescription: [test]\n---\n", want: "string"},
		{name: "numeric license", directory: "skill", body: "---\nname: skill\ndescription: test\nlicense: 123\n---\n", want: "license"},
		{name: "sequence compatibility", directory: "skill", body: "---\nname: skill\ndescription: test\ncompatibility: [linux]\n---\n", want: "compatibility"},
		{name: "blank compatibility", directory: "skill", body: "---\nname: skill\ndescription: test\ncompatibility: ' '\n---\n", want: "compatibility"},
		{name: "too long compatibility", directory: "skill", body: fmt.Sprintf("---\nname: skill\ndescription: test\ncompatibility: %s\n---\n", longCompatibility), want: "500"},
		{name: "numeric metadata value", directory: "skill", body: "---\nname: skill\ndescription: test\nmetadata:\n  version: 1\n---\n", want: "metadata"},
		{name: "sequence metadata", directory: "skill", body: "---\nname: skill\ndescription: test\nmetadata: [version]\n---\n", want: "metadata"},
		{name: "numeric allowed tools", directory: "skill", body: "---\nname: skill\ndescription: test\nallowed-tools: 123\n---\n", want: "allowed-tools"},
		{name: "numeric allowed tools entry", directory: "skill", body: "---\nname: skill\ndescription: test\nallowed-tools: [Read, 2]\n---\n", want: "allowed-tools"},
		{name: "unicode description length", directory: "skill", body: fmt.Sprintf("---\nname: skill\ndescription: %s\n---\n", unicodeDescription), want: "1024"},
		{name: "repeated name", directory: "skill", body: "---\nname: skill\nname: other\ndescription: test\n---\n", want: "repeated"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := writeSkillDefinition(t, filepath.Join(t.TempDir(), test.directory), test.body)
			_, err := ValidateSkill(dir)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateSkill error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateSkillOptionalFrontmatter(t *testing.T) {
	unicodeDescription := strings.Repeat("😀", 512) // 1024 UTF-16 code units.
	for _, test := range []struct {
		name string
		body string
	}{
		{name: "string allowed tools and optional fields", body: "---\nname: skill\ndescription: test\nallowed-tools: Read Write\nlicense: Apache-2.0\ncompatibility: Linux\nmetadata:\n  author: example\n  version: \"1.0\"\n---\nInstructions.\n"},
		{name: "array allowed tools", body: "---\nname: skill\ndescription: test\nallowed-tools: [Read, Write, null]\n---\nInstructions.\n"},
		{name: "allowed tools alias", body: "---\nname: skill\ndescription: test\nallowed_tools: Read Write\n---\nInstructions.\n"},
		{name: "null optional fields", body: "---\nname: skill\ndescription: test\nallowed-tools: null\nlicense: null\ncompatibility: null\nmetadata: null\n---\nInstructions.\n"},
		{name: "unicode description boundary", body: fmt.Sprintf("---\nname: skill\ndescription: %s\n---\nInstructions.\n", unicodeDescription)},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := writeSkillDefinition(t, filepath.Join(t.TempDir(), "skill"), test.body)
			if _, err := ValidateSkill(dir); err != nil {
				t.Fatalf("ValidateSkill() error = %v", err)
			}
		})
	}
}

func TestSkillRejectsSymlinkEscape(t *testing.T) {
	repo := t.TempDir()
	makeSkill(t, repo, "skills/alpha", "alpha", "Alpha skill")
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("do not copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(repo, "skills", "alpha", "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	source, err := ParseSkillSource("owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DiscoverSkills(repo, source); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("discovery error = %v, want symlink refusal", err)
	}
	destination := filepath.Join(t.TempDir(), "skills")
	if err := CopySkillDirectory(filepath.Join(repo, "skills", "alpha"), destination); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("copy error = %v, want symlink refusal", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("failed copy created destination: %v", err)
	}
}

func TestSkillRejectsEscapingSKILLMD(t *testing.T) {
	dir := makeSkill(t, t.TempDir(), "alpha", "alpha", "Alpha skill")
	outside := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(outside, []byte("---\nname: alpha\ndescription: outside\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "SKILL.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := ValidateSkill(dir); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("ValidateSkill error = %v, want symlink refusal", err)
	}
}

func TestDiscoverSkillsRejectsSymlinkedChild(t *testing.T) {
	repo := t.TempDir()
	outside := makeSkill(t, t.TempDir(), "alpha", "alpha", "Outside skill")
	if err := os.MkdirAll(filepath.Join(repo, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "skills", "alpha")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	source, err := ParseSkillSource("owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DiscoverSkills(repo, source); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("discovery error = %v, want symlink refusal", err)
	}
}

func TestCopySkillRefusesCredentialsButAllowsExamples(t *testing.T) {
	dir := makeSkill(t, t.TempDir(), "skill", "skill", "Skill")
	if err := os.WriteFile(filepath.Join(dir, ".npmrc"), []byte("//registry.npmjs.org/:_authToken=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateSkill(dir); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("credential skill validation error = %v", err)
	}
	if err := CopySkillDirectory(dir, filepath.Join(t.TempDir(), "copy")); err == nil {
		t.Fatal("copying a credential-bearing skill succeeded")
	}

	safe := makeSkill(t, t.TempDir(), "safe", "safe", "Safe")
	if err := os.WriteFile(filepath.Join(safe, ".env.example"), []byte("TOKEN=example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopySkillDirectory(safe, filepath.Join(t.TempDir(), "safe-copy")); err != nil {
		t.Fatalf("safe skill example was refused: %v", err)
	}
}

func TestCopySkillsPreflightsAllDestinations(t *testing.T) {
	alpha := makeSkill(t, t.TempDir(), "alpha", "alpha", "Alpha")
	beta := makeSkill(t, t.TempDir(), "beta", "beta", "Beta")
	destination := filepath.Join(t.TempDir(), "skills")
	if err := os.MkdirAll(filepath.Join(destination, "beta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CopySkills([]Skill{{Dir: alpha}, {Dir: beta}}, destination); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("existing destination error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(destination, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("a skill was copied before the destination preflight failed: %v", err)
	}
}

func TestCopySkillsRefusesDuplicatesAndExistingDestinations(t *testing.T) {
	first := makeSkill(t, t.TempDir(), "alpha", "alpha", "First")
	second := makeSkill(t, t.TempDir(), "alpha", "alpha", "Second")
	destination := filepath.Join(t.TempDir(), "skills")
	if err := CopySkills([]Skill{{Dir: first}, {Dir: second}}, destination); err == nil || !strings.Contains(err.Error(), "duplicate skill name") {
		t.Fatalf("duplicate copy error = %v", err)
	}

	existing := filepath.Join(destination, "alpha")
	if err := os.MkdirAll(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(existing, "keep.txt")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopySkillDirectory(first, destination); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("existing destination error = %v", err)
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "keep" {
		t.Fatalf("existing destination was changed: %q, %v", data, err)
	}
}
