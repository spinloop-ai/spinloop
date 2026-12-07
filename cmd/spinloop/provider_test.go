package main

import (
	"strings"
	"testing"
)

// The provider list shows strands only where the provider is renderable — a
// provider with required options (a Vertex project, say) lists only the
// harnesses that carry that plumbing.
func TestProviderListShowsStrandsOnlyWhereSupported(t *testing.T) {
	isolateConfig(t)
	out := captureStdout(t, func() {
		if err := runList([]string{"openrouter"}, "", false); err != nil {
			t.Fatalf("runList: %v", err)
		}
	})
	if !strings.Contains(out, "harnesses: opencode, strands, pi, lucinate") {
		t.Errorf("openrouter should list strands:\n%s", out)
	}

	out = captureStdout(t, func() {
		if err := runList([]string{"google-vertex"}, "", false); err != nil {
			t.Fatalf("runList: %v", err)
		}
	})
	if strings.Contains(out, "strands") {
		t.Errorf("google-vertex should not list strands (it needs a project the wrapper cannot carry):\n%s", out)
	}
	if !strings.Contains(out, "harnesses: opencode") {
		t.Errorf("google-vertex should list opencode:\n%s", out)
	}
}
