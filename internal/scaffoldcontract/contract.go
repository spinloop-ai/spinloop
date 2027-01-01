// Package scaffoldcontract defines the durable generated-runtime contract shared
// by scaffold writing and harness source validation.
package scaffoldcontract

// Version identifies the generated runtime's attempt execution, completion and
// evidence contract. Source archives with a different contract are incompatible.
const Version = 2

// LegacyVersion is the prompt-only contract accepted for redeployment checks.
// Shell steps require Version.
const LegacyVersion = 1
