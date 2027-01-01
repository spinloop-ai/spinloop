// Package scaffoldcontract defines the durable generated-runtime contract shared
// by scaffold writing and harness source validation.
package scaffoldcontract

const (
	// Version identifies the generated runtime's attempt execution, completion
	// and evidence contract. Source archives with a different contract are
	// incompatible.
	Version = 2
	// LegacyVersion is the immediately preceding generated contract. It remains
	// valid for invocations which do not use features added by Version.
	LegacyVersion = 1
)
