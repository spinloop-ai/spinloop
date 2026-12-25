package factory

import (
	"context"
	"strings"
	"testing"
)

func TestFargateDestinationValidationNormalizesAndRejectsUnsafeKeys(t *testing.T) {
	spec := fargateLaunchSpec{
		LogBucket: "logs", LogPrefix: "/team/logs/", LogKey: "a.log",
		WorkspaceStore: "s3", WorkspaceBucket: "workspace", WorkspacePrefix: "/team/workspaces/",
	}
	if err := validateFargateLaunchSpec(&spec); err != nil {
		t.Fatal(err)
	}
	if spec.LogPrefix != "team/logs" || spec.WorkspacePrefix != "team/workspaces" {
		t.Fatalf("destinations were not canonicalized: %+v", spec)
	}
	for _, test := range []struct {
		name   string
		mutate func(*fargateLaunchSpec)
	}{
		{name: "dot log key", mutate: func(s *fargateLaunchSpec) { s.LogKey = "../a.log" }},
		{name: "empty log segment", mutate: func(s *fargateLaunchSpec) { s.LatestLogKey = "a//b.log" }},
		{name: "dot workspace prefix", mutate: func(s *fargateLaunchSpec) { s.WorkspacePrefix = "workspaces/../outside" }},
		{name: "encoded separator", mutate: func(s *fargateLaunchSpec) { s.LogKey = "a%2Fb.log" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := spec
			test.mutate(&candidate)
			if err := validateFargateLaunchSpec(&candidate); err == nil {
				t.Fatal("unsafe destination was accepted")
			}
		})
	}
}

func TestFactoryS3PrefixCleanupAllowsOnlyIntentionalTrailingSlash(t *testing.T) {
	for _, test := range []struct {
		prefix, relative, want string
	}{
		{prefix: "logs/", relative: "a/", want: "logs/a/"},
		{prefix: "logs", relative: "", want: "logs/"},
		{prefix: "", relative: "a.log", want: "a.log"},
	} {
		got, err := joinFactoryS3Prefix(test.prefix, test.relative)
		if err != nil || got != test.want {
			t.Errorf("joinFactoryS3Prefix(%q, %q) = %q, %v; want %q", test.prefix, test.relative, got, err, test.want)
		}
	}
	for _, relative := range []string{"a/../b", "a//b", "%2E%2E/b"} {
		if _, err := joinFactoryS3Prefix("logs", relative); err == nil {
			t.Errorf("unsafe cleanup prefix %q was accepted", relative)
		}
	}
}

func TestDynamoAttemptRejectsUnsafeLogLocationBeforeWritingState(t *testing.T) {
	item := Item{ID: "a", Instructions: "do", Dir: "./a"}
	tbl, store := newAttemptTestStore(t, item, nil)
	_, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, LogLocation: "s3://logs/logs/../outside.log",
	})
	if err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Fatalf("unsafe log location error = %v", err)
	}
	rows, queryErr := tbl.queryPrefix(context.Background(), "ns", dynamoRowOutbox)
	if queryErr != nil {
		t.Fatal(queryErr)
	}
	if len(rows) != 0 {
		t.Fatalf("unsafe destination wrote durable intents: %+v", rows)
	}
}
