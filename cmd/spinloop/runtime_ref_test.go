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

func TestFactoryDeployHasRefFlag(t *testing.T) {
	flag := factoryDeployCmd().Flags().Lookup("ref")
	if flag == nil {
		t.Fatal("factory deploy does not expose --ref")
	}
	if flag.Usage == "" {
		t.Fatal("--ref help does not explain the default")
	}
}

func TestFactoryRuntimeDeployForwardsRef(t *testing.T) {
	flags, err := factoryRuntimeDeployFlagsForHosting(
		factoryDeployOptions{Ref: "feature/harness"},
		factoryHostingInput{ConfigPath: "factory.yaml"},
		"https://gateway.example/v1",
		"FLEET_GATEWAY_TOKEN",
		"token",
		"https://factory.example",
	)
	if err != nil {
		t.Fatal(err)
	}
	if flags.ref != "feature/harness" {
		t.Fatalf("runtime harness ref = %q, want feature/harness", flags.ref)
	}
}
