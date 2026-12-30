package factory

import "testing"

func TestS3LogLocationStaysInsideConfiguredPrefix(t *testing.T) {
	store := &s3LogStore{bucket: "logs", prefix: "logs/"}
	key, err := store.locationKey("s3://logs/logs/attempts/a/transcript.json")
	if err != nil || key != "logs/attempts/a/transcript.json" {
		t.Fatalf("valid location key = %q, %v", key, err)
	}
	for _, location := range []string{
		"s3://other/logs/attempts/a/transcript.json",
		"s3://logs/other/attempts/a/transcript.json",
		"s3://logs/logs/../outside.json",
		"/tmp/attempt.log",
	} {
		if _, err := store.locationKey(location); err == nil {
			t.Errorf("location %q was accepted", location)
		}
	}
}
