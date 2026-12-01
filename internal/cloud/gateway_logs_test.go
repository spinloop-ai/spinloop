package cloud

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	cwltypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
)

// The gateway reader keeps the tail of its group, oldest first, and pages
// through a long window.
func TestFetchGatewayGroupTail(t *testing.T) {
	api := &fakeLogs{pages: map[string][]*cloudwatchlogs.FilterLogEventsOutput{
		"/cloud-vm-llm/lambda/gateway": {
			page("", event("a", 1000, "stream", "first"), event("b", 2000, "stream", "second")),
		},
	}}
	got, err := fetchGatewayGroup(context.Background(), api, "/cloud-vm-llm/lambda/gateway", 10, time.Time{}, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Events) != 2 {
		t.Fatalf("events = %v, want 2", got.Events)
	}
	if got.Events[0].Message != "first" || got.Events[1].Message != "second" {
		t.Fatalf("events = %+v", got.Events)
	}
	if got.Events[0].Source != LogSourceGateway {
		t.Errorf("source = %q, want %q", got.Events[0].Source, LogSourceGateway)
	}
}

// The cap keeps the most recent events and reports how many were dropped.
func TestFetchGatewayGroupCapsTheTail(t *testing.T) {
	// 50 events, cap 10: the oldest 40 are dropped.
	var events []cwltypes.FilteredLogEvent
	for i := 0; i < 50; i++ {
		events = append(events, event(string(rune('a'+i%26))+string(rune('0'+i/26)), int64(i), "stream", "line"))
	}
	api := &fakeLogs{pages: map[string][]*cloudwatchlogs.FilterLogEventsOutput{
		"/cloud-vm-llm/lambda/gateway": {page("", events...)},
	}}
	got, err := fetchGatewayGroup(context.Background(), api, "/cloud-vm-llm/lambda/gateway", 10, time.Time{}, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Events) != 10 {
		t.Fatalf("events = %d, want 10", len(got.Events))
	}
	if got.Omitted != 40 {
		t.Errorf("omitted = %d, want 40", got.Omitted)
	}
	// The survivors are the most recent: the 50 events are oldest first, so
	// the last 10 are events 40..49.
	if got.Events[9].Timestamp.UnixMilli() != 49 {
		t.Errorf("newest kept = %d, want 49", got.Events[9].Timestamp.UnixMilli())
	}
}

// A missing group is an error naming the group, not a quiet skip.
func TestFetchGatewayGroupMissingIsAnError(t *testing.T) {
	api := &fakeLogs{errs: map[string]error{
		"/cloud-vm-llm/lambda/gateway": &cwltypes.ResourceNotFoundException{},
	}}
	_, err := fetchGatewayGroup(context.Background(), api, "/cloud-vm-llm/lambda/gateway", 10, time.Time{}, "us-east-1")
	if err == nil {
		t.Fatal("a missing group did not fail")
	}
	if !strings.Contains(err.Error(), "/cloud-vm-llm/lambda/gateway") {
		t.Errorf("error does not name the group: %v", err)
	}
}

// An ordinary failure passes through with the credentials guidance.
func TestFetchGatewayGroupFailureIsReported(t *testing.T) {
	api := &fakeLogs{errs: map[string]error{
		"/cloud-vm-llm/lambda/gateway": errors.New("ExpiredToken: the token has expired"),
	}}
	_, err := fetchGatewayGroup(context.Background(), api, "/cloud-vm-llm/lambda/gateway", 10, time.Time{}, "us-east-1")
	if err == nil {
		t.Fatal("a failing group did not fail")
	}
	if !strings.Contains(err.Error(), "AWS credentials") {
		t.Errorf("error does not guide the fix: %v", err)
	}
}

// FetchGatewayLogs requires a group name.
func TestFetchGatewayLogsRequiresAGroup(t *testing.T) {
	if _, err := FetchGatewayLogs(context.Background(), "us-east-1", "", 10, time.Time{}); err == nil {
		t.Fatal("an empty group did not fail")
	}
}

// An endlessly paging window is reported, not truncated silently.
func TestFetchGatewayGroupStopsPagingAnUnboundedWindow(t *testing.T) {
	endless := make([]*cloudwatchlogs.FilterLogEventsOutput, 0, maxLogPages+1)
	for i := 0; i <= maxLogPages; i++ {
		endless = append(endless, page("more", event(fmt.Sprintf("e%d", i), int64(1000+i), "stream", "line")))
	}
	api := &fakeLogs{pages: map[string][]*cloudwatchlogs.FilterLogEventsOutput{
		"/cloud-vm-llm/lambda/gateway": endless,
	}}

	_, err := fetchGatewayGroup(context.Background(), api, "/cloud-vm-llm/lambda/gateway", 10, time.Time{}, "us-east-1")
	if err == nil {
		t.Fatal("an endlessly paging window should be reported, not truncated silently")
	}
	if !strings.Contains(err.Error(), "more output") {
		t.Errorf("error = %q, want it to name the paging cap", err)
	}
	if len(api.calls) != maxLogPages {
		t.Errorf("made %d requests, want the cap of %d", len(api.calls), maxLogPages)
	}
}

// A start time bounds the window — a poll resuming from the overlap behind the
// newest event must not re-ask the whole tail.
func TestFetchGatewayGroupHonoursTheStartBound(t *testing.T) {
	api := &fakeLogs{pages: map[string][]*cloudwatchlogs.FilterLogEventsOutput{
		"/cloud-vm-llm/lambda/gateway": {page("", event("a", 1000, "stream", "line"))},
	}}
	start := time.UnixMilli(500)
	if _, err := fetchGatewayGroup(context.Background(), api, "/cloud-vm-llm/lambda/gateway", 10, start, "us-east-1"); err != nil {
		t.Fatal(err)
	}
	if api.calls[0].StartTime == nil || *api.calls[0].StartTime != 500 {
		t.Errorf("start bound = %v, want 500", api.calls[0].StartTime)
	}
}
