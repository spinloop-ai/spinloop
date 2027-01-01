package factorycontext

import "testing"

func TestCredentialFilePolicy(t *testing.T) {
	for _, path := range []string{
		".docker/config.json", "nested/.docker/config.json", ".gitconfig", ".aws/credentials",
		"nested/.ssh/id_ed25519", ".git-credentials", ".netrc", ".npmrc", ".pypirc",
		".cargo/credentials", ".cargo/credentials.toml", ".env", ".env.production",
		"id_rsa", "private.pem", ".git/config",
	} {
		t.Run(path, func(t *testing.T) {
			if !CredentialFile(path) {
				t.Fatalf("CredentialFile(%q) = false, want refusal", path)
			}
		})
	}
	for _, path := range []string{
		"README.md", ".env.example", ".npmrc.example", "credentials/SKILL.md",
	} {
		t.Run("safe_"+path, func(t *testing.T) {
			if CredentialFile(path) {
				t.Fatalf("CredentialFile(%q) = true, want safe path", path)
			}
		})
	}
	if !CredentialFileAtRoot(".aws", ".") || !CredentialFileAtRoot(".docker", "config.json") {
		t.Fatal("selected credential roots were not refused")
	}
	if CredentialFileAtRoot("credentials", "SKILL.md") {
		t.Fatal("a valid skill named credentials was refused")
	}
}

func TestCredentialContentRefusesOnlyCredentialBearingGitmodules(t *testing.T) {
	for _, test := range []struct {
		name    string
		content string
		want    bool
	}{
		{name: "https", content: "[submodule \"x\"]\n\turl = https://github.com/owner/repo.git\n", want: false},
		{name: "scp git", content: "url = git@github.com:owner/repo.git\n", want: false},
		{name: "ssh git", content: "url = ssh://git@github.com/owner/repo.git\n", want: false},
		{name: "malformed path with safe ssh git", content: "url = ssh://git@github.com/owner/repo.git/%zz\n", want: false},
		{name: "encoded ssh git", content: "url = ssh://%67%69%74@github.com/owner/repo.git\n", want: false},
		{name: "partially encoded ssh git", content: "url = ssh://g%69t@github.com/owner/repo.git\n", want: false},
		{name: "malformed encoded ssh git", content: "url = ssh://git%zz@github.com/owner/repo.git\n", want: true},
		{name: "malformed encoded ssh username", content: "url = ssh://%67%69%74%zz@github.com/owner/repo.git\n", want: true},
		{name: "https password", content: "url = https://user:secret@github.com/owner/repo.git\n", want: true},
		{name: "https token", content: "url = https://token@github.com/owner/repo.git\n", want: true},
		{name: "malformed https password", content: "url = https://user:secret@github.com/owner/repo.git/%zz\n", want: true},
		{name: "ssh password", content: "url = ssh://git:secret@github.com/owner/repo.git\n", want: true},
		{name: "scp user", content: "url = user@github.com:owner/repo.git\n", want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := CredentialContent(".gitmodules", []byte(test.content)); got != test.want {
				t.Fatalf("CredentialContent() = %v, want %v", got, test.want)
			}
		})
	}
	if CredentialContent(".gitmodules.example", []byte("url = https://token@github.com/owner/repo.git\n")) {
		t.Fatal("safe .gitmodules example was refused")
	}
}
