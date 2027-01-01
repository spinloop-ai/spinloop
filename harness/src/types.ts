// spinloop-managed by spinloop runtime deploy.
// Attempt identity and claim are required so the factory can fence completion.
export interface AttemptInput {
  attemptId: string;
  claim: string;
  prompt?: string;
  run?: string;
  workflow?: string;
  step?: string;
  stepIndex?: number;
  stepCount?: number;
  // The control plane is trusted. Deployment environment values take
  // precedence; these fields are compatibility fallbacks for older deployments.
  factoryApiUrl?: string;
  factoryApiSecretArn?: string;
  // The exact secret version whose value produced this attempt's credential.
  factoryApiSecretVersion?: string;
  itemId?: string;
  logKey?: string;
  sessionId?: string;
  // Assigned by the HTTP runtime for each accepted invocation. It is not
  // supplied by the factory and is never a credential.
  deliveryId?: string;
  workspaceBucket?: string;
  workspacePrefix?: string;
  workspaceExcludes?: string[];
  // Optional, non-secret context delivery. The bundle is an S3 object beneath
  // the attempt workspace prefix; contextHash is its SHA-256 content digest.
  contextBundle?: string;
  // SHA-256 of the downloaded bundle, verified before extraction.
  contextHash?: string;
  // Canonical launch-manifest identity retained for factory recovery. The
  // bundle's root context-manifest.json must carry the same hash; this field
  // is not a substitute for the bundle digest above.
  contextManifestHash?: string;
  logBucket?: string;
  logPrefix?: string;
  // Set by the runtime before the staging intent and final transcript. It is
  // carried in both so the factory can reconcile or promote the exact object.
  stagedWorkspaceLocation?: string;
  maxIterations?: number;
  maxTokens?: number;
  timeoutSeconds?: number;
}
