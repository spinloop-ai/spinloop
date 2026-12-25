package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// trustedLocalAttemptLogPath resolves a legacy local log only beneath an
// explicitly configured root. Runtime completion and recovery evidence never
// call this helper: those paths require an S3 location instead. Evaluating
// symlinks keeps a trusted root from becoming a way to read an arbitrary file
// through a link inside it.
func trustedLocalAttemptLogPath(root, location string) (string, error) {
	if root == "" {
		return "", fmt.Errorf("the attempt log location %q requires an explicitly trusted local log root", location)
	}
	if location == "" {
		return "", fmt.Errorf("the attempt log location is empty")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolving the trusted attempt log root: %v", err)
	}
	rootResolved, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", fmt.Errorf("resolving the trusted attempt log root: %v", err)
	}
	candidateAbs, err := filepath.Abs(location)
	if err != nil {
		return "", fmt.Errorf("resolving the attempt log location: %v", err)
	}
	candidateResolved, err := filepath.EvalSymlinks(candidateAbs)
	if err != nil {
		if os.IsNotExist(err) {
			// The caller treats a missing legacy file as absent. Do not follow a
			// symlink in a missing path while checking the lexical confinement.
			candidateResolved = candidateAbs
		} else {
			return "", fmt.Errorf("resolving the attempt log location: %v", err)
		}
	}
	rel, err := filepath.Rel(rootResolved, candidateResolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("the attempt log location %q is outside the trusted local log root", location)
	}
	return candidateResolved, nil
}

// validateRuntimeAttemptLogLocation is the evidence boundary shared by the
// memory and DynamoDB attempt stores. A runtime may name only an S3 object;
// local paths are not evidence and must never reach os.ReadFile through this
// path.
func validateRuntimeAttemptLogLocation(location string) error {
	if location == "" {
		return nil
	}
	if !strings.HasPrefix(location, "s3://") {
		return fmt.Errorf("the attempt log location %q is not an S3 URI; local files are not accepted as runtime evidence", location)
	}
	_, _, err := parseFactoryS3URI(location)
	return err
}
