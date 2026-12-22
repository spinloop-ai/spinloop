package daemonclient

import "testing"

func TestValidateServeArgsRejectsSchemeRelativeCredentials(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "separate value", args: []string{"--mmproj-url", "//user:password@example.com/projector"}},
		{name: "equals value", args: []string{"--mmproj-url=//user:password@example.com/projector"}},
		{name: "combined flag and value", args: []string{"--mmproj-url //user:password@example.com/projector"}},
		{name: "whitespace around value", args: []string{"--mmproj-url", "  //user:password@example.com/projector  "}},
		{name: "encoded userinfo", args: []string{"--mmproj-url", "//user%3Apassword%40example.com/projector"}},
		{name: "encoded scheme relative", args: []string{"--mmproj-url", "%2F%2Fuser%3Apassword%40example.com%2Fprojector"}},
		{name: "encoded absolute", args: []string{"--model-url", "http%3A%2F%2Fuser%3Apassword%40example.com%2Fprojector"}},
		{name: "encoded delimiter", args: []string{"--mmproj-url", "http:%2f%2fuser:password@example.com/projector"}},
		{name: "bare userinfo", args: []string{"--mmproj-url", "user:password@example.com/projector"}},
		{name: "username only userinfo", args: []string{"--mmproj-url", "user@example.com/projector"}},
		{name: "bare host query", args: []string{"--custom", "example.com/projector?token=secret"}},
		{name: "encoded bare host query", args: []string{"--custom", "example.com/projector%3Ftoken%3Dsecret"}},
		{name: "absolute encoded userinfo", args: []string{"--mmproj-url", "http://user%3Apassword@example.com/projector"}},
		{name: "backslash scheme", args: []string{"--mmproj-url", "http:\\user:password@example.com\\projector"}},
		{name: "standalone", args: []string{"//user:password@example.com/projector"}},
		{name: "standalone leading dash", args: []string{"-//user:password@example.com/projector"}},
		{name: "standalone bare host query", args: []string{"-example.com/projector?token=secret"}},
		{name: "leading dash value", args: []string{"--mmproj-url", "-//user:password@example.com/projector"}},
		{name: "leading equals value", args: []string{"--mmproj-url", "=//user:password@example.com/projector"}},
		{name: "leading plus value", args: []string{"--mmproj-url", "+//user:password@example.com/projector"}},
		{name: "bare host fragment", args: []string{"--custom", "example.com/projector#fragment"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := ValidateServeArgs(test.args, nil); err == nil {
				t.Fatalf("ValidateServeArgs accepted %v", test.args)
			}
		})
	}
}

func TestValidateServeArgsAllowsOrdinaryValues(t *testing.T) {
	args := []string{
		"--temp", "0.7",
		"--mmproj", "./models/projector.gguf",
		"--note", "user@example.com",
		"--curl", "foo@bar/baz",
		"org/model",
		"C:\\models\\projector.gguf",
	}
	if err := ValidateServeArgs(args, nil); err != nil {
		t.Fatalf("ordinary values rejected: %v", err)
	}
	if err := ValidateServeArgs([]string{"--mmproj-url", "//cdn.example.com/projector"}, nil); err != nil {
		t.Fatalf("safe scheme-relative URL rejected: %v", err)
	}
	if err := ValidateServeArgs([]string{"--model-url=http://example.com/projector"}, nil); err != nil {
		t.Fatalf("safe absolute URL rejected: %v", err)
	}
}

func TestValidateURLReferenceHandlesEncodedAndSchemeRelativeForms(t *testing.T) {
	for _, raw := range []string{
		"//user:password@example.com/projector",
		"//user%3Apassword%40example.com/projector",
		"%2F%2Fuser%3Apassword%40example.com%2Fprojector",
		"http:%2f%2fuser:password@example.com/projector",
		"http%3A%2F%2Fuser%3Apassword%40example.com%2Fprojector",
		"user:password@example.com/projector",
		"example.com/projector?token=secret",
		"example.com/projector#fragment",
	} {
		if err := ValidateURLReference(raw, nil); err == nil {
			t.Errorf("ValidateURLReference accepted %q", raw)
		}
	}
	for _, raw := range []string{"/tmp/user@example.com", "org/model", "C:\\models\\projector.gguf", "temp=0.5", "foo@bar/baz"} {
		if err := ValidateURLReference(raw, nil); err != nil {
			t.Errorf("ordinary value %q rejected: %v", raw, err)
		}
	}
}

func TestValidateURLOutboundRejectsSchemeRelative(t *testing.T) {
	for _, raw := range []string{
		"//user:password@example.com/projector",
		"//cdn.example.com/projector",
		"%2F%2Fcdn.example.com%2Fprojector",
	} {
		if err := ValidateURL(raw, nil); err == nil {
			t.Errorf("ValidateURL accepted outbound reference %q", raw)
		}
	}
}
