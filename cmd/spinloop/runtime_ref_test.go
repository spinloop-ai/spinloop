package main

import "testing"

func TestRuntimeHarnessRef(t *testing.T) {
	original := version
	t.Cleanup(func() { version = original })
	cases := []struct {
		name     string
		version  string
		override string
		want     string
	}{
		{name: "clean release without v", version: "1.13.0", want: "v1.13.0"},
		{name: "clean release with v", version: "v1.13.0", want: "v1.13.0"},
		{name: "development build", version: "dev", want: "main"},
		{name: "dirty build", version: "v1.13.0-dirty", want: "main"},
		{name: "override wins", version: "1.13.0", override: "feature/harness", want: "feature/harness"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			version = tc.version
			if got := runtimeHarnessRef(tc.override); got != tc.want {
				t.Fatalf("runtimeHarnessRef(%q) = %q, want %q", tc.override, got, tc.want)
			}
		})
	}
}

func TestRuntimeDeployHasRefFlag(t *testing.T) {
	flag := runtimeDeployCmd().Flags().Lookup("ref")
	if flag == nil {
		t.Fatal("runtime deploy does not expose --ref")
	}
	if flag.Usage == "" {
		t.Fatal("--ref help does not explain the default")
	}
}
