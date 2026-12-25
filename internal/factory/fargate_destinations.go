package factory

import "fmt"

// validateFactoryConfigDestinations canonicalizes the S3 destinations before a
// launcher or supervisor uses them. It deliberately does not require a bucket
// for a local/test workspace; the real workspace constructor remains the
// authority for that configuration error.
func validateFactoryConfigDestinations(hc FactoryConfig) error {
	if hc.Workspace != nil {
		if hc.Workspace.Bucket != "" {
			if err := validateFactoryS3Bucket(hc.Workspace.Bucket); err != nil {
				return fmt.Errorf("workspace.bucket is invalid: %v", err)
			}
		}
		if hc.Workspace.StoreName() == "s3" || hc.Workspace.Prefix != "" {
			prefix, err := normalizeFactoryS3Prefix(hc.Workspace.Prefix, "workspaces")
			if err != nil {
				return fmt.Errorf("workspace.prefix is unsafe: %v", err)
			}
			hc.Workspace.Prefix = prefix
		}
	}
	if hc.State != nil {
		if hc.State.LogsBucket != "" {
			if err := validateFactoryS3Bucket(hc.State.LogsBucket); err != nil {
				return fmt.Errorf("state.logs-bucket is invalid: %v", err)
			}
		}
		if hc.State.LogsBucket != "" || hc.State.LogsPrefix != "" {
			prefix, err := normalizeFactoryS3Prefix(hc.State.LogsPrefix, DefaultLogPrefix)
			if err != nil {
				return fmt.Errorf("state.logs-prefix is unsafe: %v", err)
			}
			hc.State.LogsPrefix = prefix
		}
	}
	return nil
}

// validateFargateLaunchSpec is the final destination check for both the host
// launcher and the supervisor. Log keys are relative object keys, not full S3
// URIs; full locations are checked by the attempt store instead.
func validateFargateLaunchSpec(spec *fargateLaunchSpec) error {
	if spec == nil {
		return fmt.Errorf("the fargate launch specification is missing")
	}
	if spec.LogBucket != "" {
		if err := validateFactoryS3Bucket(spec.LogBucket); err != nil {
			return fmt.Errorf("the fargate log bucket is invalid: %v", err)
		}
		prefix, err := normalizeFactoryS3Prefix(spec.LogPrefix, DefaultLogPrefix)
		if err != nil {
			return fmt.Errorf("the fargate log prefix is unsafe: %v", err)
		}
		spec.LogPrefix = prefix
	} else if spec.LogPrefix != "" {
		// A prefix without a bucket is not an AWS destination. Normalize it to
		// reject ambiguous input, but leave bucket validation to the caller.
		prefix, err := normalizeFactoryS3Prefix(spec.LogPrefix, DefaultLogPrefix)
		if err != nil {
			return fmt.Errorf("the fargate log prefix is unsafe: %v", err)
		}
		spec.LogPrefix = prefix
	}
	for _, key := range []string{spec.LogKey, spec.LatestLogKey} {
		if key == "" {
			continue
		}
		if err := validateFactoryS3Key(key); err != nil {
			return fmt.Errorf("the fargate log key %q is unsafe: %v", key, err)
		}
	}
	if spec.WorkspaceBucket != "" {
		if err := validateFactoryS3Bucket(spec.WorkspaceBucket); err != nil {
			return fmt.Errorf("the fargate workspace bucket is invalid: %v", err)
		}
	}
	if spec.WorkspaceStore == "s3" || spec.WorkspacePrefix != "" {
		prefix, err := normalizeFactoryS3Prefix(spec.WorkspacePrefix, "workspaces")
		if err != nil {
			return fmt.Errorf("the fargate workspace prefix is unsafe: %v", err)
		}
		spec.WorkspacePrefix = prefix
	}
	return nil
}
