// spinloop-managed by spinloop runtime deploy.
import type { AttemptInput } from './types.js';

// Go's net/url.PathEscape uses encodePathSegment semantics. In particular it
// leaves $&+:=@ alone but escapes !'()* and every slash. The generic URI-
// component encoder has different ASCII rules and produces different S3 keys.
export function pathEscape(value: string): string {
  let encoded = '';
  for (const byte of new TextEncoder().encode(value)) {
    const char = String.fromCharCode(byte);
    const alphaNumeric = byte >= 0x30 && byte <= 0x39 ||
      byte >= 0x41 && byte <= 0x5a || byte >= 0x61 && byte <= 0x7a;
    if (alphaNumeric || '-_.~'.includes(char) || '$&+:=@'.includes(char)) {
      encoded += char;
    } else {
      encoded += '%' + byte.toString(16).toUpperCase().padStart(2, '0');
    }
  }
  return encoded;
}

// This is the one relative S3 key rule used by workspace, staging and log
// writes. Dot segments are rejected even when percent-encoded; S3 does not
// normalize them, but another caller might.
export function validateS3Key(key: string): void {
  if (!key || key.startsWith('/') || key.includes('\\') || /[\x00-\x1f\x7f]/.test(key)) {
    throw new Error('the S3 key is not a safe relative key');
  }
  for (const segment of key.split('/')) {
    if (!segment || segment === '.' || segment === '..') {
      throw new Error('the S3 key contains an empty or dot segment');
    }
    let decoded = segment;
    try { decoded = decodeURIComponent(segment); } catch { throw new Error('the S3 key has invalid percent encoding'); }
    if (decoded === '.' || decoded === '..' || /[\\/]/.test(decoded)) {
      throw new Error('the S3 key contains an encoded dot segment or separator');
    }
  }
}

export function normalizeS3Prefix(prefix: string, fallback: string): string {
  const normalized = prefix.replace(/^\/+|\/+$/g, '') || fallback;
  validateS3Key(normalized);
  return normalized;
}

export function joinS3Key(prefix: string, relative: string): string {
  validateS3Key(relative);
  if (!prefix) return relative;
  const normalized = normalizeS3Prefix(prefix, '');
  const key = normalized + '/' + relative;
  validateS3Key(key);
  return key;
}

function deploymentValue(deployed: string | undefined, supplied: string | undefined, label: string): string {
  if (deployed !== undefined && supplied !== undefined && supplied !== deployed) {
    throw new Error('the invocation ' + label + ' does not match the deployment');
  }
  return deployed ?? supplied ?? '';
}

export function workspaceBucketAndPrefix(input: AttemptInput): { bucket: string; prefix: string } {
  const deployedBucket = process.env.SPINLOOP_WORKSPACE_BUCKET;
  const bucket = deploymentValue(deployedBucket, input.workspaceBucket, 'workspace bucket');
  if (!bucket) throw new Error('no S3 workspace bucket is configured');
  const deployedPrefix = process.env.SPINLOOP_WORKSPACE_PREFIX;
  const prefix = normalizeS3Prefix(deployedPrefix ?? input.workspacePrefix ?? '', 'workspaces');
  if (deployedPrefix !== undefined && input.workspacePrefix !== undefined &&
      normalizeS3Prefix(input.workspacePrefix, 'workspaces') !== prefix) {
    throw new Error('the invocation workspace prefix does not match the deployment');
  }
  return { bucket, prefix };
}

export function logBucketAndPrefix(input: AttemptInput): { bucket: string; prefix: string } {
  const deployedBucket = process.env.SPINLOOP_LOG_BUCKET;
  const suppliedBucket = deployedBucket === undefined ?
    input.logBucket || input.workspaceBucket || process.env.SPINLOOP_WORKSPACE_BUCKET : input.logBucket;
  const bucket = deploymentValue(deployedBucket, suppliedBucket, 'log bucket');
  if (!bucket) throw new Error('no S3 log bucket is configured');
  const deployedPrefix = process.env.SPINLOOP_LOG_PREFIX;
  const prefix = normalizeS3Prefix(deployedPrefix ?? input.logPrefix ?? '', 'logs');
  if (deployedPrefix !== undefined && input.logPrefix !== undefined &&
      normalizeS3Prefix(input.logPrefix, 'logs') !== prefix) {
    throw new Error('the invocation log prefix does not match the deployment');
  }
  return { bucket, prefix };
}

export function stagingSnapshotKey(input: AttemptInput): { bucket: string; key: string } {
  const { bucket, prefix } = workspaceBucketAndPrefix(input);
  for (const [name, value] of [['item', input.itemId], ['attempt', input.attemptId], ['claim', input.claim]] as const) {
    if (!value || value === '.' || value === '..') {
      throw new Error('the workspace invocation has an unsafe ' + name + ' identity');
    }
  }
  const relative = 'staging/' + pathEscape(input.itemId!) + '/' +
    pathEscape(input.attemptId) + '/' + pathEscape(input.claim) + '.tar.gz';
  return { bucket, key: joinS3Key(prefix, relative) };
}

export function stagingWorkspaceLocation(input: AttemptInput): string {
  const snapshot = stagingSnapshotKey(input);
  return 's3://' + snapshot.bucket + '/' + snapshot.key;
}

export function validateStagedWorkspaceLocation(input: AttemptInput, location: string): { bucket: string; key: string } {
  const expected = stagingWorkspaceLocation(input);
  if (location !== expected) throw new Error('the transcript workspace location is not the immutable staging object');
  const configured = workspaceBucketAndPrefix(input);
  if (!location.startsWith('s3://')) throw new Error('the workspace pointer is not an S3 URI');
  const withoutScheme = location.slice('s3://'.length);
  const slash = withoutScheme.indexOf('/');
  const bucket = slash < 0 ? '' : withoutScheme.slice(0, slash);
  const key = slash < 0 ? '' : withoutScheme.slice(slash + 1);
  validateS3Key(key);
  if (!bucket || bucket !== configured.bucket || !key.startsWith(configured.prefix + '/')) {
    throw new Error('the workspace pointer is outside the configured destination');
  }
  return { bucket, key };
}

export function parseS3Location(location: string, configured: { bucket: string; prefix: string }): { bucket: string; key: string } {
  if (!location.startsWith('s3://')) throw new Error('the workspace pointer is not an S3 URI');
  const withoutScheme = location.slice('s3://'.length);
  const slash = withoutScheme.indexOf('/');
  const bucket = slash < 0 ? '' : withoutScheme.slice(0, slash);
  const key = slash < 0 ? '' : withoutScheme.slice(slash + 1);
  validateS3Key(key);
  if (!bucket || bucket !== configured.bucket || !key.startsWith(configured.prefix + '/')) {
    throw new Error('the workspace pointer is outside the configured destination');
  }
  return { bucket, key };
}
