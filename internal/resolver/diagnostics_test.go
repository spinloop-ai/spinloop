package resolver

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/spinloop"
)

func TestResolveAliasSanitisesMalformedRemoteContent(t *testing.T) {
	const (
		canary     = "canary-remote-content&<secret>"
		credential = "user:canary-password@example.com"
	)
	for _, test := range []struct {
		name   string
		body   string
		preset bool
	}{
		{
			name: "Spinloop parser",
			body: "PROVIDER llamacpp\nMODEL org/model\nPARAM = " + canary + " https://" + credential + "/private\n",
		},
		{
			name:   "preset parser",
			body:   "[model]\n[broken " + canary + " https://" + credential + "/private\n",
			preset: true,
		},
		{
			name: "deployment value",
			body: "PROVIDER llamacpp\nMODEL org/model\nPARALLEL " + canary + "\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()

			target := server.URL + "/" + canary + "/Spinloop"
			if test.preset {
				source := filepath.Join(t.TempDir(), "Spinloop")
				writeResolverFile(t, source, "PROVIDER llamacpp\nMODEL org/model\nPRESET "+target+"\n")
				target = source
			}
			registerResolverAlias(t, t.TempDir(), "broken", target)
			_, err := ResolveAlias("broken")
			if err == nil {
				t.Fatal("expected malformed remote content to fail")
			}
			for _, secret := range []string{canary, credential, server.URL, target} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("resolution error disclosed %q: %q", secret, err.Error())
				}
			}
			if !strings.Contains(err.Error(), "alias") {
				t.Errorf("error lost its actionable alias context: %q", err.Error())
			}
		})
	}
}

func TestDeriveDeploymentSanitisesRemotePresetContent(t *testing.T) {
	const (
		canary     = "canary-direct-remote-preset"
		credential = "user:direct-remote-password@example.com"
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("[model]\n[broken " + canary + " https://" + credential + "/private\n"))
	}))
	defer server.Close()

	selection := spinloop.Selection{Provider: "llamacpp", Preset: server.URL + "/" + canary}
	_, err := DeriveDeployment(selection, filepath.Join(t.TempDir(), "Spinloop"), DeploymentOptions{})
	if err == nil {
		t.Fatal("expected malformed remote preset content to fail")
	}
	for _, secret := range []string{canary, credential, server.URL} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("derivation error disclosed %q: %q", secret, err.Error())
		}
	}
}
