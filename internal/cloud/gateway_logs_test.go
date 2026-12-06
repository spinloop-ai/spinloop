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

// A zero start reads the tail itself: newest first from the floor the API
// accepts, never the group's whole history — the read that comes back sparse
// or empty over a large group of sparse streams is the one with no start.
func TestFetchGatewayGroupTailReadIsNewestFirstFromTheFloor(t *testing.T) {
	api := &fakeLogs{pages: map[string][]*cloudwatchlogs.FilterLogEventsOutput{
		"/cloud-vm-llm/lambda/gateway": {page("", event("a", 1000, "stream", "line"))},
	}}
	if _, err := fetchGatewayGroup(context.Background(), api, "/cloud-vm-llm/lambda/gateway", 10, time.Time{}, "us-east-1"); err != nil {
		t.Fatal(err)
	}
	if len(api.calls) != 1 {
		t.Fatalf("made %d requests, want 1", len(api.calls))
	}
	in := api.calls[0]
	if in.StartTime == nil || *in.StartTime != gatewayTailFloor.UnixMilli() {
		t.Errorf("start = %v, want the floor %v", in.StartTime, gatewayTailFloor)
	}
	if in.StartFromHead == nil || *in.StartFromHead {
		t.Error("the tail read is not newest first")
	}
}

// The tail read stops at the cap even when more pages are promised: the
// newest limit events are already held, and paging the rest of the group away
// is exactly the unbounded work the tail exists to avoid.
func TestFetchGatewayGroupTailReadStopsAtTheCap(t *testing.T) {
	// One page of 50 events promising more, cap 10.
	var events []cwltypes.FilteredLogEvent
	for i := 0; i < 50; i++ {
		events = append(events, event(string(rune('a'+i%26))+string(rune('0'+i/26)), int64(i), "stream", "line"))
	}
	api := &fakeLogs{pages: map[string][]*cloudwatchlogs.FilterLogEventsOutput{
		"/cloud-vm-llm/lambda/gateway": {page("more", events...)},
	}}
	got, err := fetchGatewayGroup(context.Background(), api, "/cloud-vm-llm/lambda/gateway", 10, time.Time{}, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(api.calls) != 1 {
		t.Errorf("made %d requests, want the read to stop at the cap", len(api.calls))
	}
	if len(got.Events) != 10 {
		t.Fatalf("events = %d, want 10", len(got.Events))
	}
	// The survivors are the newest: the page arrives newest first, so the
	// first ten held are events 49 down to 40.
	if got.Events[9].Timestamp.UnixMilli() != 49 || got.Events[0].Timestamp.UnixMilli() != 40 {
		t.Errorf("kept = %d..%d, want the newest ten (40..49)",
			got.Events[0].Timestamp.UnixMilli(), got.Events[9].Timestamp.UnixMilli())
	}
	if got.Omitted != 40 {
		t.Errorf("omitted = %d, want 40", got.Omitted)
	}
}

// A tail read of a group smaller than the cap pages through it all: the cap
// stops the read at the newest limit, it does not cut a short window.
func TestFetchGatewayGroupTailReadPagesAShortGroup(t *testing.T) {
	api := &fakeLogs{pages: map[string][]*cloudwatchlogs.FilterLogEventsOutput{
		"/cloud-vm-llm/lambda/gateway": {
			page("more", event("a", 1000, "stream", "first")),
			page("", event("b", 2000, "stream", "second")),
		},
	}}
	got, err := fetchGatewayGroup(context.Background(), api, "/cloud-vm-llm/lambda/gateway", 10, time.Time{}, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(api.calls) != 2 {
		t.Errorf("made %d requests, want the short group paged through", len(api.calls))
	}
	if len(got.Events) != 2 || got.Events[0].Message != "first" || got.Events[1].Message != "second" {
		t.Errorf("events = %+v, want both, oldest first", got.Events)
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

// An endlessly paging window is reported, not truncated silently — on a
// bounded window, which is the only kind that pages at all: the tail read
// stops at the cap it is holding instead of paging on (see
// TestFetchGatewayGroupTailReadStopsAtTheCap).
func TestFetchGatewayGroupStopsPagingAnUnboundedWindow(t *testing.T) {
	endless := make([]*cloudwatchlogs.FilterLogEventsOutput, 0, maxLogPages+1)
	for i := 0; i <= maxLogPages; i++ {
		endless = append(endless, page("more", event(fmt.Sprintf("e%d", i), int64(1000+i), "stream", "line")))
	}
	api := &fakeLogs{pages: map[string][]*cloudwatchlogs.FilterLogEventsOutput{
		"/cloud-vm-llm/lambda/gateway": endless,
	}}

	_, err := fetchGatewayGroup(context.Background(), api, "/cloud-vm-llm/lambda/gateway", 10, time.UnixMilli(500), "us-east-1")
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
// newest event must not re-ask the whole tail. The bounded window is read
// oldest first: it is a window the reader has to sweep, not a tail it can ask
// for newest first.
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
	if api.calls[0].StartFromHead != nil {
		t.Errorf("a bounded window should not ask newest first: %v", *api.calls[0].StartFromHead)
	}
}
