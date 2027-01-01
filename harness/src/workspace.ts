// spinloop-managed by spinloop runtime deploy.
import { createHash } from 'node:crypto';
import { constants, type Stats } from 'node:fs';
import { chmod, copyFile, lstat, mkdir, mkdtemp, open, readdir, readFile, realpath, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve, sep } from 'node:path';
import { GetObjectCommand, PutObjectCommand, S3Client } from '@aws-sdk/client-s3';
import { tool, type ToolList } from '@strands-agents/sdk';
import type { AgentSkills, Skill } from '@strands-agents/sdk/vended-plugins/skills';
import { c as createTar, x as extractTar } from 'tar';
import { z } from 'zod';
import { workspaceExcludes } from './config.js';
import { joinS3Key, parseS3Location, pathEscape, stagingSnapshotKey, stagingWorkspaceLocation, workspaceBucketAndPrefix } from './keys.js';
import { throwIfAborted, withinSignal } from './signal.js';
import type { AttemptInput } from './types.js';

export { stagingSnapshotKey, stagingWorkspaceLocation };

const s3 = new S3Client({});

async function lstatNoFollow(path: string, signal?: AbortSignal): Promise<Stats | undefined> {
  try {
    return await withinSignal(lstat(path), signal);
  } catch (error) {
    if ((error as { code?: string }).code === 'ENOENT') return undefined;
    throw error;
  }
}

const factoryContextDirectory = '.spinloop/context';
const factorySkillsDirectory = '.agents/skills';
const contextManifestFile = 'context-manifest.json';

const contextSkillManifestSchema = z.object({
  name: z.string(),
  path: z.string().optional(),
  destination: z.string().optional(),
  contentHash: z.string().optional(),
}).strict();
const contextItemManifestSchema = z.object({
  id: z.string(),
  kind: z.enum(['repo', 'skill']),
  source: z.string().optional(),
  repository: z.string().optional(),
  path: z.string().optional(),
  commit: z.string().optional(),
  destination: z.string().optional(),
  contentHash: z.string().optional(),
  skills: z.array(contextSkillManifestSchema).optional(),
}).strict();
const contextManifestSchema = z.object({
  items: z.array(contextItemManifestSchema).min(1),
  hash: z.string().regex(/^[0-9a-f]{64}$/),
}).strict();

type ContextItemManifest = z.infer<typeof contextItemManifestSchema>;
type ContextManifestMetadata = z.infer<typeof contextManifestSchema>;

function normalizeArchivePath(path: unknown): string {
  if (typeof path !== 'string' || !path || path.includes('\\') || path.includes('\0') || /[\x00-\x1f\x7f]/.test(path)) {
    throw new Error('workspace archives contain an unsafe path');
  }
  if (path === '.' || path === './') return '.';
  if (path.startsWith('/') || /^[A-Za-z]:/.test(path)) {
    throw new Error('workspace archives may not contain absolute paths');
  }
  let value = path.startsWith('./') ? path.slice(2) : path;
  if (value.endsWith('/')) value = value.slice(0, -1);
  if (!value) return '.';
  const parts = value.split('/');
  if (parts.some((part) => !part || part === '.' || part === '..')) {
    throw new Error('workspace archives contain an empty or dot path segment');
  }
  return parts.join('/');
}

function rejectArchiveEntry(entry: unknown): void {
  const type = (entry as { type?: unknown } | null)?.type;
  if (type === 'SymbolicLink' || type === 'Link' || type === 'GNULongLink') {
    throw new Error('workspace snapshots may not contain symbolic or hard links');
  }
  // Device, FIFO and other special entries are not workspace content. Tar
  // metadata entries are handled by the tar reader and are not extracted as
  // filesystem objects.
  if (type && !['File', 'Directory', 'ContiguousFile', 'PaxHeader', 'GlobalPaxHeader', 'GNULongName'].includes(String(type))) {
    throw new Error('workspace archives may not contain special entries');
  }
}

function archiveFilter(root: string, onError: (error: unknown) => void) {
  const rootPath = resolve(root);
  return (path: string, entry: unknown): boolean => {
    try {
      const normalized = normalizeArchivePath(path);
      rejectArchiveEntry(entry);
      const target = resolve(rootPath, normalized);
      if (target !== rootPath && !target.startsWith(rootPath + sep)) {
        throw new Error('workspace archive entry escapes its destination');
      }
      return true;
    } catch (error) {
      // tar does not reliably turn an exception thrown by filter into its
      // returned promise rejection. Skip the entry and surface the recorded
      // error after extraction instead of allowing a stream-level crash.
      onError(error);
      return false;
    }
  };
}

// Check the actual directory entries without following links. This also catches
// a dangling link, for which realpath/stat alone would report ENOENT and could
// accidentally make a later write appear safe.
async function assertNoLinks(root: string, signal?: AbortSignal): Promise<void> {
  const rootInfo = await lstatNoFollow(root, signal);
  if (!rootInfo || rootInfo.isSymbolicLink() || !rootInfo.isDirectory()) {
    throw new Error('workspace root is missing, a symbolic link, or not a directory');
  }
  const visit = async (directory: string): Promise<void> => {
    throwIfAborted(signal);
    const names = await withinSignal(readdir(directory), signal);
    for (const name of names) {
      throwIfAborted(signal);
      const path = join(directory, name);
      const info = await lstatNoFollow(path, signal);
      if (!info) continue;
      if (info.isSymbolicLink()) {
        throw new Error('workspace paths may not contain symbolic links, including dangling links');
      }
      if (info.isDirectory()) {
        await visit(path);
      } else if (info.nlink > 1) {
        throw new Error('workspace snapshots may not contain hard-link entries');
      }
    }
  };
  await visit(root);
}

export class WorkspaceSyncError extends Error {
  constructor(message: string, readonly phase: 'local' | 'upload', options?: { cause?: unknown }) {
    super(message, options);
    this.name = 'WorkspaceSyncError';
  }
}

export function isAmbiguousWorkspaceUpload(error: unknown): boolean {
  return error instanceof WorkspaceSyncError && error.phase === 'upload';
}

async function writeWorkspaceFile(path: string, content: string, signal?: AbortSignal): Promise<void> {
  // O_NOFOLLOW closes the final-component race left by a check-then-write
  // sequence. The parent components were checked with lstat above.
  const flags = constants.O_WRONLY | constants.O_CREAT | constants.O_TRUNC |
    (constants.O_NOFOLLOW ?? 0);
  const handle = await withinSignal(open(path, flags, 0o600), signal);
  try {
    await withinSignal(handle.writeFile(content, 'utf8'), signal);
    throwIfAborted(signal);
  } finally {
    await handle.close();
  }
}

async function readWorkspaceFile(path: string, signal?: AbortSignal): Promise<string> {
  const flags = constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0);
  const handle = await withinSignal(open(path, flags), signal);
  try {
    return await withinSignal(handle.readFile('utf8'), signal);
  } finally {
    await handle.close();
  }
}

function missingObject(error: unknown): boolean {
  const candidate = error as { name?: string; code?: string; Code?: string; $metadata?: { httpStatusCode?: number } };
  const codes = [candidate?.name, candidate?.code, candidate?.Code];
  if (codes.includes('NoSuchBucket')) return false;
  if (codes.includes('NoSuchKey') || codes.includes('NotFound')) return true;
  return candidate?.$metadata?.httpStatusCode === 404;
}

function regexLiteral(value: string): string {
  return value.replace(/[.+^${}()|[\]\\]/g, '\\$&');
}

function excludeMatch(pattern: string, value: string): boolean {
  let expression = '^';
  for (let index = 0; index < pattern.length; index += 1) {
    const char = pattern[index];
    if (char === '\\') {
      if (index + 1 >= pattern.length) throw new Error('invalid workspace exclude pattern: trailing escape');
      expression += regexLiteral(pattern[index + 1]);
      index += 1;
    } else if (char === '*') {
      expression += '.*';
    } else if (char === '?') {
      expression += '.';
    } else if (char === '[') {
      const end = pattern.indexOf(']', index + 1);
      if (end < 0) throw new Error('invalid workspace exclude pattern: unclosed character class');
      let content = pattern.slice(index + 1, end);
      let negated = false;
      if (content.startsWith('!') || content.startsWith('^')) {
        negated = true;
        content = content.slice(1);
      }
      let safe = '';
      for (let part = 0; part < content.length; part += 1) {
        if (content[part] === '\\' && part + 1 < content.length) {
          safe += regexLiteral(content[part + 1]);
          part += 1;
        } else if (content[part] === '[' || content[part] === ']' || content[part] === '^') {
          safe += '\\' + content[part];
        } else {
          safe += content[part];
        }
      }
      expression += '[' + (negated ? '^' : '') + safe + ']';
      index = end;
    } else {
      expression += regexLiteral(char);
    }
  }
  return new RegExp(expression + '$').test(value);
}

function snapshotKey(input: AttemptInput): { bucket: string; key: string } {
  const { bucket, prefix } = workspaceBucketAndPrefix(input);
  if (!input.itemId || input.itemId === '.' || input.itemId === '..' || input.itemId.includes('/') || input.itemId.includes('\\')) {
    throw new Error('the workspace invocation has an unsafe item id');
  }
  return { bucket, key: joinS3Key(prefix, 'items/' + input.itemId + '.tar.gz') };
}

function pointedSnapshotKey(input: AttemptInput, location: string): { bucket: string; key: string } {
  return parseS3Location(location, workspaceBucketAndPrefix(input));
}

export interface PreparedWorkspace {
  dir: string;
  // parentDir is the private mkdtemp parent. Root shell execution keeps it
  // root-owned and traverse-only so nobody can replace the workspace or archive.
  parentDir: string;
  // beforeUpload runs after the local archive is complete and immediately
  // before the first S3 write. The runtime uses it to persist a staging intent.
  sync: (signal?: AbortSignal, beforeUpload?: () => Promise<void>) => Promise<string>;
  cleanup: () => Promise<void>;
}

export interface WorkspacePointer {
  location: string;
  pointer: boolean;
}

interface ContextMaterialisation {
  // The manifest, rather than whatever happens to be in the archive, defines
  // factory ownership. Sibling user files and skills are never excluded.
  ownedPaths: Set<string>;
}

function emptyContextMaterialisation(): ContextMaterialisation {
  return { ownedPaths: new Set<string>() };
}

function contextDigest(value: string): string {
  const match = /^(?:sha256[:=-])?([0-9a-fA-F]{64})$/.exec(value.trim());
  if (!match) throw new Error('contextHash must be a SHA-256 hex digest');
  return match[1].toLowerCase();
}

function contextManifestDigest(value: string): string {
  const match = /^([0-9a-fA-F]{64})$/.exec(value.trim());
  if (!match) throw new Error('contextManifestHash must be a SHA-256 hex digest');
  return match[1].toLowerCase();
}

function safeContextComponent(value: string): boolean {
  return value.length > 0 && value !== '.' && value !== '..' && value.toLowerCase() !== '.git' &&
    !/[\\/\x00-\x1f\x7f]/.test(value);
}

function safeContextRelative(value: string): boolean {
  if (value === '.') return true;
  if (!value || value.startsWith('/') || value.includes('\\')) return false;
  return value.split('/').every((part) => part !== '' && part !== '.' && part !== '..');
}

function validContextSkillName(value: string): boolean {
  return value.length <= 64 && /^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(value);
}

// encoding/json.Marshal uses struct field order and escapes HTML characters.
// Reproduce that representation so the metadata hash is the same canonical
// identity as the factory's ContextManifest hash, including for Unicode input.
function goJSONString(value: string): string {
  let normalized = '';
  for (let index = 0; index < value.length; index += 1) {
    const code = value.charCodeAt(index);
    if (code >= 0xd800 && code <= 0xdbff) {
      const next = value.charCodeAt(index + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        normalized += value[index] + value[index + 1];
        index += 1;
      } else {
        normalized += '\ufffd';
      }
    } else if (code >= 0xdc00 && code <= 0xdfff) {
      normalized += '\ufffd';
    } else {
      normalized += value[index];
    }
  }
  return JSON.stringify(normalized)
    .replace(/</g, '\\u003c')
    .replace(/>/g, '\\u003e')
    .replace(/&/g, '\\u0026')
    .replace(/\u2028/g, '\\u2028')
    .replace(/\u2029/g, '\\u2029');
}

function canonicalJSONValue(value: unknown): string {
  if (typeof value === 'string') return goJSONString(value);
  if (Array.isArray(value)) return '[' + value.map(canonicalJSONValue).join(',') + ']';
  if (value && typeof value === 'object') {
    return '{' + Object.entries(value).map(([key, child]) => goJSONString(key) + ':' + canonicalJSONValue(child)).join(',') + '}';
  }
  throw new Error('context manifest contains a non-JSON value');
}

function canonicalContextItems(items: readonly ContextItemManifest[]): unknown[] {
  return items.map((item) => {
    const value: Record<string, unknown> = {
      id: item.id,
      kind: item.kind,
      // These fields are not omitempty in the Go manifest. Missing values have
      // the same zero value when encoding/json unmarshals the metadata.
      source: item.source ?? '',
    };
    for (const key of ['repository', 'path', 'commit', 'destination', 'contentHash'] as const) {
      if (item[key]) value[key] = item[key];
    }
    if (item.skills && item.skills.length > 0) {
      value.skills = item.skills.map((skill): Record<string, unknown> => {
        const skillValue: Record<string, unknown> = { name: skill.name, path: skill.path ?? '' };
        if (skill.destination) skillValue.destination = skill.destination;
        if (skill.contentHash) skillValue.contentHash = skill.contentHash;
        return skillValue;
      });
    }
    return value;
  });
}

function expectedContextPaths(items: readonly ContextItemManifest[]): string[] {
  const paths = new Set<string>();
  const seenIDs = new Set<string>();
  const seenSkills = new Set<string>();
  for (const item of items) {
    if (!safeContextComponent(item.id)) throw new Error('context manifest item has an unsafe ID');
    if (seenIDs.has(item.id)) throw new Error('context manifest item ID is repeated: ' + item.id);
    seenIDs.add(item.id);
    if (item.kind === 'repo') {
      const root = factoryContextDirectory + '/' + item.id;
      if (item.destination && item.destination !== root) throw new Error('context manifest item has an unsafe destination');
      if (item.path === '.') throw new Error('context repository path "." is non-canonical');
      if (item.path && !safeContextRelative(item.path)) throw new Error('context manifest item has an unsafe repository path');
      paths.add(root);
      continue;
    }
    if (!item.skills || item.skills.length === 0) throw new Error('context skill item has no selected skills');
    if (item.destination && item.destination !== factorySkillsDirectory) {
      throw new Error('context manifest skill item has an unsafe destination');
    }
    for (const skill of item.skills) {
      if (!validContextSkillName(skill.name)) throw new Error('context manifest contains an invalid skill name');
      if (!skill.path || !safeContextRelative(skill.path)) throw new Error('context manifest skill has an unsafe path');
      const root = factorySkillsDirectory + '/' + skill.name;
      if (skill.destination && skill.destination !== root) throw new Error('context manifest skill has an unsafe destination');
      if (seenSkills.has(skill.name)) throw new Error('context manifest skill is repeated: ' + skill.name);
      seenSkills.add(skill.name);
      paths.add(root);
    }
  }
  if (paths.size === 0) throw new Error('context manifest must select at least one context root');
  return [...paths];
}

function contextSourceRootName(path: string | undefined): string {
  if (!path || path === '.') return '';
  return path.split('/').pop() || '';
}

function validContextCoordinatePart(value: string): boolean {
  return value.length > 0 && value !== '.' && value !== '..' && value.toLowerCase() !== '.git' &&
    !/[%:(@?#\\\s]/.test(value);
}

function cleanContextRepositoryName(value: string): string {
  const name = value.endsWith('.git') ? value.slice(0, -4) : value;
  return validContextCoordinatePart(name) ? name : '';
}

function contextRepositoryRootName(coordinate: string | undefined): string {
  if (!coordinate || coordinate.startsWith('/') || coordinate.startsWith('./') || coordinate.startsWith('../') ||
    coordinate.startsWith('~/') || /^[A-Za-z]:/.test(coordinate) ||
    /[\s\\\x00-\x1f\x7f]/.test(coordinate) || /[?#]/.test(coordinate)) return '';
  if (coordinate.includes('://')) {
    let url: URL;
    try { url = new URL(coordinate); } catch { return ''; }
    if (!url.host || (url.protocol !== 'https:' && url.protocol !== 'ssh:') || /%2f|%5c|%00/i.test(url.pathname)) return '';
    if (url.username || url.password) {
      const authority = coordinate.slice(coordinate.indexOf('://') + 3).split(/[/?#]/, 1)[0];
      const userinfo = authority.slice(0, authority.lastIndexOf('@'));
      let username = '';
      try { username = decodeURIComponent(url.username); } catch { return ''; }
      if (url.protocol !== 'ssh:' || username !== 'git' || userinfo.includes(':')) return '';
    }
    const remainder = coordinate.slice(coordinate.indexOf('://') + 3);
    const pathStart = remainder.indexOf('/');
    const rawPath = pathStart < 0 ? '' : remainder.slice(pathStart);
    const parts = rawPath.replace(/^\//, '').split('/');
    if (parts.length < 2 || parts.some((part) => !validContextCoordinatePart(part))) return '';
    return cleanContextRepositoryName(parts[1]);
  }
  const at = coordinate.indexOf('@');
  const colon = coordinate.indexOf(':', at + 1);
  if (at > 0 && colon > at) {
    const host = coordinate.slice(at + 1, colon);
    if (coordinate.slice(0, at) !== 'git' || !host || /[@/\\?:#]/.test(host)) return '';
    const parts = coordinate.slice(colon + 1).split('/');
    if (parts.length < 2 || parts.some((part) => !validContextCoordinatePart(part))) return '';
    return cleanContextRepositoryName(parts[1]);
  }
  const parts = coordinate.split('/');
  if (parts.some((part) => !validContextCoordinatePart(part))) return '';
  const first = parts[0];
  const host = (first === 'github.com' || first === 'www.github.com' || first === 'localhost' || first.includes('.')) &&
    (parts.length >= 3 || first === 'github.com' || first === 'www.github.com');
  const repositoryParts = host ? parts.slice(1) : parts;
  if (repositoryParts.length < 2) return '';
  return cleanContextRepositoryName(repositoryParts[1]);
}

function contextItemSourceRootName(item: ContextItemManifest): string {
  const selected = contextSourceRootName(item.path);
  if (selected) return selected;
  for (const coordinate of [item.repository, item.source]) {
    const name = contextRepositoryRootName(coordinate);
    if (name) return name;
  }
  return '';
}

function contextRootSourceNames(items: readonly ContextItemManifest[]): Map<string, string> {
  const roots = new Map<string, string>();
  for (const item of items) {
    if (item.kind === 'repo') {
      roots.set(factoryContextDirectory + '/' + item.id, contextItemSourceRootName(item));
    } else {
      for (const skill of item.skills ?? []) {
        roots.set(factorySkillsDirectory + '/' + skill.name, contextSourceRootName(skill.path));
      }
    }
  }
  return roots;
}

function parseContextManifest(raw: string, suppliedHash?: string): { ownedPaths: Set<string>; sourceRoots: Map<string, string> } {
  let value: unknown;
  try {
    value = JSON.parse(raw);
  } catch (error) {
    throw new Error('context manifest metadata is not valid JSON', { cause: error });
  }
  let manifest: ContextManifestMetadata;
  try {
    manifest = contextManifestSchema.parse(value);
  } catch (error) {
    throw new Error('context manifest metadata is invalid', { cause: error });
  }
  const ownedPaths = new Set(expectedContextPaths(manifest.items));
  const canonicalHash = createHash('sha256').update(canonicalJSONValue(canonicalContextItems(manifest.items))).digest('hex');
  if (manifest.hash !== canonicalHash) throw new Error('context manifest hash does not match its items');
  if (suppliedHash !== undefined && contextManifestDigest(suppliedHash) !== manifest.hash) {
    throw new Error('context manifest hash mismatch');
  }
  return { ownedPaths, sourceRoots: contextRootSourceNames(manifest.items) };
}

function contextGitmodulesEntry(path: string): boolean {
  const name = path.toLowerCase().replace(/\\/g, '/').replace(/^\.\//, '');
  return name === '.gitmodules' || name.endsWith('/.gitmodules');
}

function gitmodulesURLCredential(value: string): boolean {
  if (!value) return false;
  const schemeEnd = value.indexOf('://');
  if (schemeEnd >= 0) {
    const scheme = value.slice(0, schemeEnd).toLowerCase();
    const remainder = value.slice(schemeEnd + 3);
    const authorityEnd = /[/?#]/.exec(remainder);
    const authority = authorityEnd ? remainder.slice(0, authorityEnd.index) : remainder;
    const at = authority.lastIndexOf('@');
    if (at < 0) return false;
    const userinfo = authority.slice(0, at);
    const colon = userinfo.indexOf(':');
    let username = colon < 0 ? userinfo : userinfo.slice(0, colon);
    try { username = decodeURIComponent(username); } catch { /* fail closed below */ }
    // ssh://git@host is the ordinary safe Git URL. Any other userinfo,
    // including an empty password after git:, is credential-bearing.
    return !(scheme === 'ssh' && username === 'git' && colon < 0);
  }
  const at = value.indexOf('@');
  return at > 0 && value.slice(0, at) !== 'git';
}

function gitmodulesCredential(content: string): boolean {
  for (const rawLine of content.split('\n')) {
    const line = rawLine.trim();
    if (!line || line.startsWith('#') || line.startsWith(';') || line.startsWith('[')) continue;
    const equals = line.indexOf('=');
    if (equals < 0 || line.slice(0, equals).trim().toLowerCase() !== 'url') continue;
    const value = line.slice(equals + 1).trim().replace(/^["']+/, '').replace(/["']+$/, '');
    if (gitmodulesURLCredential(value)) return true;
  }
  return false;
}

function contextCredentialRootDirectory(rootName: string): boolean {
  const base = rootName.toLowerCase().replace(/\\/g, '/').split('/').pop() || '';
  return ['.git', '.aws', '.ssh', '.docker', '.cargo', '.kube', '.config', '.terraform.d'].includes(base);
}

function contextCredentialEntry(path: string, content?: string, rootName?: string): boolean {
  const normalizedRoot = rootName?.toLowerCase().replace(/\\/g, '/').replace(/^\.\//, '');
  const policyPath = normalizedRoot && contextCredentialRootDirectory(normalizedRoot)
    ? (path === '.' || path === '' ? normalizedRoot : normalizedRoot + '/' + path)
    : path;
  const name = policyPath.toLowerCase().replace(/\\/g, '/').replace(/^\.\//, '');
  const parts = name.split('/');
  if (parts.some((part) => part === '.git')) return true;
  const base = parts[parts.length - 1];
  // Explicit examples and samples are safe, matching the factory policy.
  if (base.endsWith('.example') || base.endsWith('.sample')) return false;
  for (let index = 0; index < parts.length; index += 1) {
    const part = parts[index];
    if (part === '.aws' || part === '.ssh') return true;
    if (part === '.docker' && parts[index + 1] === 'config.json') return true;
    if (part === '.cargo' && (parts[index + 1] === 'credentials' || parts[index + 1] === 'credentials.toml')) return true;
    if (part === '.kube' && parts[index + 1] === 'config') return true;
    if (part === '.config' && (parts[index + 1] === 'gcloud' ||
      (parts[index + 1] === 'gh' && parts[index + 2] === 'hosts.yml'))) return true;
    if (part === '.terraform.d' && parts[index + 1] === 'credentials.tfrc.json') return true;
  }
  if (['.gitconfig', '.git-credentials', '.netrc', '_netrc', '.npmrc', '.pypirc',
    'credentials', 'credentials.json', 'credentials.toml', '.vault-token', '.s3cfg', '.rclone.conf',
    'id_rsa', 'id_dsa', 'id_ecdsa', 'id_ed25519', 'id_x25519'].includes(base)) return true;
  if (base === '.env' || base.startsWith('.env.')) return true;
  if (base.endsWith('.pem') || base.endsWith('.key') || base.endsWith('.p12') || base.endsWith('.pfx')) return true;
  return contextGitmodulesEntry(policyPath) && content !== undefined && gitmodulesCredential(content);
}

function contextPathWithin(path: string, root: string): boolean {
  return path === root || path.startsWith(root + '/');
}

async function validateContextArchiveEntries(
  root: string,
  expectedRoots: readonly string[],
  sourceRoots: ReadonlyMap<string, string>,
  signal?: AbortSignal,
): Promise<void> {
  const visit = async (directory: string, prefix: string): Promise<void> => {
    throwIfAborted(signal);
    const names = await withinSignal(readdir(directory), signal);
    for (const name of names.sort()) {
      const relative = prefix ? prefix + '/' + name : name;
      const path = join(directory, name);
      const info = await lstatNoFollow(path, signal);
      if (!info) continue;
      if (info.isSymbolicLink()) throw new Error('context bundle contains a symbolic link');
      if (relative === contextManifestFile) {
        if (!info.isFile()) throw new Error('context manifest metadata must be a regular file');
        continue;
      }
      const expected = expectedRoots.find((candidate) =>
        contextPathWithin(relative, candidate));
      const sourceRelative = expected
        ? relative === expected ? '.' : relative.slice(expected.length + 1)
        : undefined;
      const rootName = expected ? sourceRoots.get(expected) : undefined;
      if (info.isDirectory()) {
        if (expected && contextCredentialEntry(sourceRelative!, undefined, rootName)) {
          throw new Error('context bundle contains a credential or Git entry: ' + relative);
        }
        // Tar archives commonly contain ancestor directory entries. Permit
        // only ancestors and descendants of manifest-owned roots; every other
        // directory is outside the bundle layout.
        const allowed = expectedRoots.some((candidate) =>
          contextPathWithin(relative, candidate) || candidate.startsWith(relative + '/'));
        if (!allowed) throw new Error('context bundle entry is outside the manifest layout: ' + relative);
        await visit(path, relative);
        continue;
      }
      if (!info.isFile()) throw new Error('context bundle contains a special entry: ' + relative);
      if (!expected || !relative.startsWith(expected + '/')) {
        throw new Error('context bundle entry is outside the manifest layout: ' + relative);
      }
      const content = contextGitmodulesEntry(sourceRelative!) ? await readWorkspaceFile(path, signal) : undefined;
      if (contextCredentialEntry(sourceRelative!, content, rootName)) {
        const kind = contextGitmodulesEntry(sourceRelative!) ? 'credential-bearing .gitmodules' : 'credential or Git entry';
        throw new Error('context bundle contains a ' + kind + ': ' + relative);
      }
    }
  };
  await visit(root, '');
  for (const expected of expectedRoots) {
    const info = await lstatNoFollow(join(root, expected), signal);
    if (!info || info.isSymbolicLink() || !info.isDirectory()) {
      throw new Error('context bundle is missing expected context root ' + expected);
    }
  }
}

async function validateContextBundle(root: string, suppliedHash: string | undefined, signal?: AbortSignal): Promise<ContextMaterialisation> {
  const metadataPath = join(root, contextManifestFile);
  const metadataInfo = await lstatNoFollow(metadataPath, signal);
  if (!metadataInfo || metadataInfo.isSymbolicLink() || !metadataInfo.isFile()) {
    throw new Error('context bundle must contain a regular context-manifest.json metadata file');
  }
  const raw = await readWorkspaceFile(metadataPath, signal);
  const { ownedPaths, sourceRoots } = parseContextManifest(raw, suppliedHash);
  const expectedRoots = [...ownedPaths];
  await validateContextArchiveEntries(root, expectedRoots, sourceRoots, signal);
  // Keep the metadata as archive-only control data. In particular, it must
  // not become a workspace file or appear in the subsequent snapshot sync.
  await withinSignal(rm(metadataPath, { force: true }), signal);
  return { ownedPaths };
}

async function contextRootsToExclude(workspaceRoot: string, materialisation: ContextMaterialisation, signal?: AbortSignal): Promise<Set<string>> {
  const roots = new Set<string>();
  for (const rootName of [factoryContextDirectory, factorySkillsDirectory]) {
    const owned = [...materialisation.ownedPaths].filter((path) => path.startsWith(rootName + '/'));
    if (owned.length === 0) continue;
    const rootPath = join(workspaceRoot, rootName);
    const info = await lstatNoFollow(rootPath, signal);
    if (!info?.isDirectory() || info.isSymbolicLink()) continue;
    const names = await withinSignal(readdir(rootPath), signal);
    // tar prunes a filtered directory and all of its children. Only omit the
    // root itself when every immediate child is factory-owned; otherwise keep
    // the root so unrelated user entries in a mixed tree are not pruned.
    if (names.every((name) => materialisation.ownedPaths.has(rootName + '/' + name))) roots.add(rootName);
  }
  return roots;
}

async function assertNoContextCollisions(workspaceRoot: string, materialisation: ContextMaterialisation, signal?: AbortSignal): Promise<void> {
  for (const relative of materialisation.ownedPaths) {
    const target = join(workspaceRoot, relative);
    const existing = await lstatNoFollow(target, signal);
    if (existing) {
      throw new Error('context bundle collides with existing workspace path ' + relative);
    }
  }
}

async function mergeContextTree(source: string, target: string, signal?: AbortSignal): Promise<void> {
  const info = await lstatNoFollow(source, signal);
  if (!info) throw new Error('context extraction disappeared before materialisation');
  if (info.isSymbolicLink()) throw new Error('context bundle contains a symbolic link');
  if (info.isDirectory()) {
    const existing = await lstatNoFollow(target, signal);
    if (existing && (existing.isSymbolicLink() || !existing.isDirectory())) {
      throw new Error('context bundle crosses a non-directory workspace path');
    }
    if (!existing) await withinSignal(mkdir(target), signal);
    const names = await withinSignal(readdir(source), signal);
    for (const name of names.sort()) {
      await mergeContextTree(join(source, name), join(target, name), signal);
    }
    return;
  }
  if (!info.isFile()) throw new Error('context bundle contains a non-regular entry');
  if (await lstatNoFollow(target, signal)) {
    throw new Error('context bundle would overwrite an existing workspace file');
  }
  // COPYFILE_EXCL is the final no-overwrite guard; the parent directories were
  // checked with lstat above and the workspace is private to this attempt.
  await withinSignal(copyFile(source, target, constants.COPYFILE_EXCL), signal);
  await withinSignal(chmod(target, info.mode & 0o777), signal);
}

async function materialiseContextBundle(
  input: AttemptInput,
  work: string,
  workspaceRoot: string,
  signal?: AbortSignal,
): Promise<ContextMaterialisation> {
  if (!input.contextBundle) {
    if (input.contextHash) throw new Error('contextHash requires a contextBundle');
    if (input.contextManifestHash) throw new Error('contextManifestHash requires a contextBundle');
    return emptyContextMaterialisation();
  }
  if (!input.contextHash) throw new Error('contextBundle requires a contextHash');
  const withoutScheme = input.contextBundle.startsWith('s3://') ? input.contextBundle.slice(5) : '';
  const authority = withoutScheme.split('/')[0];
  if (!withoutScheme || authority.includes('@') || input.contextBundle.includes('?') || input.contextBundle.includes('#')) {
    throw new Error('context bundle location must be a plain S3 URI');
  }
  let location: { bucket: string; key: string };
  let configured: { bucket: string; prefix: string };
  try {
    configured = workspaceBucketAndPrefix(input);
    location = parseS3Location(input.contextBundle, configured);
  } catch (error) {
    throw new Error('context bundle is outside the configured attempt workspace', { cause: error });
  }
  const relativeKey = location.key.slice(configured.prefix.length + 1);
  const expected = 'attempts/' + pathEscape(input.attemptId) + '/context.tar.gz';
  if (relativeKey !== expected) throw new Error('context bundle is not scoped to this attempt');
  const response = await withinSignal(s3.send(
    new GetObjectCommand({ Bucket: location.bucket, Key: location.key }),
    signal ? { abortSignal: signal } : {},
  ), signal);
  if (!response.Body) throw new Error('the context bundle has no body');
  const bytes = await withinSignal(response.Body.transformToByteArray(), signal);
  const actualDigest = createHash('sha256').update(bytes).digest('hex');
  if (actualDigest !== contextDigest(input.contextHash)) {
    throw new Error('context bundle hash mismatch');
  }
  const archive = join(work, 'context.tar.gz');
  await withinSignal(writeFile(archive, bytes), signal);
  // Extract into a fresh private directory first. This lets us reject links
  // and collisions before any context file is merged into the mirrored
  // workspace, while keeping the archive itself outside both directories.
  const contextRoot = join(work, 'context');
  await withinSignal(mkdir(contextRoot), signal);
  let archiveError: unknown;
  let metadataEntries = 0;
  const recordArchiveError = (error: unknown): void => { archiveError ??= error; };
  await withinSignal(extractTar({ file: archive, cwd: contextRoot, gzip: true, strict: true, preservePaths: false, unlink: true,
    filter: archiveFilter(contextRoot, recordArchiveError),
    onentry: (entry) => {
      try {
        rejectArchiveEntry(entry);
        const normalized = normalizeArchivePath(entry.path);
        if (normalized === contextManifestFile) metadataEntries += 1;
        if (normalized === '.' && entry.type && entry.type !== 'Directory') {
          throw new Error('context bundle root entry must be a directory');
        }
      } catch (error) {
        recordArchiveError(error);
      }
    },
  }), signal);
  if (archiveError) throw archiveError;
  if (metadataEntries !== 1) throw new Error('context bundle must contain exactly one context-manifest.json metadata file');
  await assertNoLinks(contextRoot, signal);
  const materialisation = await validateContextBundle(contextRoot, input.contextManifestHash, signal);
  await assertNoContextCollisions(workspaceRoot, materialisation, signal);
  await mergeContextTree(contextRoot, workspaceRoot, signal);
  await assertNoLinks(workspaceRoot, signal);
  return materialisation;
}

// Mirror the item snapshot into a private scratch directory. The archive is
// kept outside that directory so it can never become workspace content. New
// snapshots are uploaded only to an immutable attempt/claim staging key.
export async function prepareWorkspace(input: AttemptInput, parentSignal?: AbortSignal, pointer?: WorkspacePointer): Promise<PreparedWorkspace> {
  const work = await withinSignal(mkdtemp(join(tmpdir(), 'spinloop-workspace-')), parentSignal);
  const dir = join(work, 'workspace');
  const archive = join(work, 'snapshot.tar.gz');
  let cleaned = false;
  const cleanup = async () => {
    if (!cleaned) {
      await rm(work, { recursive: true, force: true });
      cleaned = true;
    }
  };
  try {
    await withinSignal(mkdir(dir, { recursive: true }), parentSignal);
    let snapshotBucket = '';
    let key = '';
    let hasSnapshot = true;
    if (pointer?.pointer && !pointer.location) {
      hasSnapshot = false;
    } else {
      const snapshot = pointer?.pointer ? pointedSnapshotKey(input, pointer.location) : snapshotKey(input);
      snapshotBucket = snapshot.bucket;
      key = snapshot.key;
    }
    if (hasSnapshot) {
      try {
        const response = await withinSignal(s3.send(
          new GetObjectCommand({ Bucket: snapshotBucket, Key: key }),
          parentSignal ? { abortSignal: parentSignal } : {},
        ), parentSignal);
        if (!response.Body) throw new Error('the workspace snapshot has no body');
        const bytes = await withinSignal(response.Body.transformToByteArray(), parentSignal);
        await withinSignal(writeFile(archive, bytes, { mode: 0o600 }), parentSignal);
        let archiveError: unknown;
        const recordArchiveError = (error: unknown): void => { archiveError ??= error; };
        await withinSignal(extractTar({ file: archive, cwd: dir, gzip: true, strict: true, preservePaths: false, unlink: true,
          filter: archiveFilter(dir, recordArchiveError),
          onentry: (entry) => {
            try {
              rejectArchiveEntry(entry);
              normalizeArchivePath(entry.path);
            } catch (error) {
              recordArchiveError(error);
            }
          },
        }), parentSignal);
        if (archiveError) throw archiveError;
        await assertNoLinks(dir, parentSignal);
      } catch (error) {
        if (!missingObject(error)) throw error;
      }
    }
    // Context is delivered only after the ordinary snapshot has been mirrored
    // and validated. It never gets fetched from Git or from operator-local
    // state by the runtime.
    const contextMaterialisation = await materialiseContextBundle(input, work, dir, parentSignal);
    const staging = stagingSnapshotKey(input);
    let syncPromise: Promise<string> | undefined;
    return {
      dir,
      parentDir: work,
      sync: (signal?: AbortSignal, beforeUpload?: () => Promise<void>) => {
        if (!syncPromise) {
          let uploadStarted = false;
          syncPromise = (async () => {
            const configured = workspaceExcludes(input);
            let rootsToExclude = new Set<string>();
            type EntryStat = { isDirectory?: () => boolean; isSymbolicLink?: () => boolean; type?: string; nlink?: number };
            const excluded = (filePath: string, stat: EntryStat): boolean => {
              const parts = filePath.split('/').filter((part) => part && part !== '.');
              const normalized = parts.join('/');
              const directory = typeof stat.isDirectory === 'function' ? stat.isDirectory() : stat.type === 'Directory';
              // Exclude only the exact context/skill paths delivered by this
              // bundle and their descendants. A user's sibling skills, other
              // .agents content, and unrelated .spinloop content still sync.
              if (directory && rootsToExclude.has(normalized)) return true;
              for (const owned of contextMaterialisation.ownedPaths) {
                if (normalized === owned || normalized.startsWith(owned + '/')) return true;
              }
              const directories = directory ? parts : parts.slice(0, -1);
              return directories.some((part) => configured.some((pattern) => excludeMatch(pattern, part)));
            };
            try {
              await assertNoLinks(dir, signal);
              rootsToExclude = await contextRootsToExclude(dir, contextMaterialisation, signal);
              await withinSignal(createTar({ file: archive, cwd: dir, gzip: true, follow: false, portable: true,
                filter: (filePath, stat) => {
                  const entryType = 'type' in stat ? stat.type : undefined;
                  const symbolic = entryType === 'SymbolicLink' ||
                    'isSymbolicLink' in stat && typeof stat.isSymbolicLink === 'function' && stat.isSymbolicLink();
                  const linkCount = 'nlink' in stat ? stat.nlink : undefined;
                  const directory = entryType === 'Directory' ||
                    'isDirectory' in stat && typeof stat.isDirectory === 'function' && stat.isDirectory();
                  const hardLink = entryType === 'Link' ||
                    typeof linkCount === 'number' && linkCount > 1 && !directory;
                  if (symbolic || hardLink) {
                    throw new Error('workspace snapshots may not contain symbolic or hard links');
                  }
                  return !excluded(filePath, stat);
                },
                onWriteEntry: (entry) => rejectArchiveEntry(entry),
              }, ['.']), signal);
              const body = await withinSignal(readFile(archive), signal);
              // Persist the exact staging location before the first S3 write.
              // A local tar/read/intent failure therefore never looks like an
              // ambiguous upload, while an S3 failure is conservatively fenced.
              if (beforeUpload) await withinSignal(beforeUpload(), signal);
              uploadStarted = true;
              await withinSignal(s3.send(
                new PutObjectCommand({ Bucket: staging.bucket, Key: staging.key, Body: body }),
                signal ? { abortSignal: signal } : {},
              ), signal);
              return 's3://' + staging.bucket + '/' + staging.key;
            } catch (error) {
              if (uploadStarted) {
                throw new WorkspaceSyncError('workspace upload outcome is ambiguous; reconcile the staged snapshot', 'upload', { cause: error });
              }
              throw new WorkspaceSyncError('workspace archive preparation failed', 'local', { cause: error });
            }
          })().catch((error) => {
            // Never automatically retry an ambiguous upload: the first request
            // may have committed even though its response was lost.
            if (!(error instanceof WorkspaceSyncError && error.phase === 'upload')) syncPromise = undefined;
            throw error;
          });
        }
        return syncPromise;
      },
      cleanup,
    };
  } catch (error) {
    await cleanup();
    throw error;
  }
}

export interface AgentSkill {
  name: string;
  description: string;
  instructions: string;
  allowedTools: string[];
  directory: string;
  // Keep the SDK instance so AgentSkills can register the actual activation
  // tool rather than reconstructing skills from prompt text.
  skill: Skill;
}

function invalidSkill(relative: string, error: unknown): Error {
  const fault = error instanceof Error ? error.message : String(error);
  return new Error('invalid skill ' + relative + ': ' + fault, { cause: error });
}

function validSkillName(name: string, directoryName: string): boolean {
  return name.length >= 1 && name.length <= 64 &&
    /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/.test(name) &&
    !name.includes('--') && name === directoryName;
}

function skillFrontmatterSource(content: string): string {
  const stripped = content.trim();
  if (!stripped.startsWith('---')) throw new Error('SKILL.md must start with --- frontmatter delimiter');
  const match = stripped.substring(3).match(/\n^---\s*$/m);
  if (!match || match.index === undefined) throw new Error('SKILL.md frontmatter missing closing delimiter');
  return stripped.substring(3, match.index + 3).trim();
}

// The SDK retries malformed colon-containing plain scalars with this exact
// fallback. Apply it before validating raw nodes so valid existing skills do
// not regress while numeric and structured values remain distinguishable.
function fixYamlColons(source: string): string {
  return source.split('\n').map((line) => {
    const match = /^(\s*\w[\w-]*):\s+(.+)$/.exec(line);
    if (!match) return line;
    const value = match[2];
    if (value && !value.startsWith('"') && !value.startsWith("'") && value.includes(':')) {
      return match[1] + ': "' + value.replace(/\\/g, '\\\\').replace(/"/g, '\\"') + '"';
    }
    return line;
  }).join('\n');
}

async function validateRawSkillFrontmatter(content: string): Promise<void> {
  const { parseDocument, isMap, isSeq, isScalar } = await import('yaml');
  const source = skillFrontmatterSource(content);
  const parse = (value: string) => parseDocument(value, { uniqueKeys: false });
  let document = parse(source);
  if (document.errors.length > 0) document = parse(fixYamlColons(source));
  if (document.errors.length > 0) {
    throw new Error('SKILL.md has invalid frontmatter', { cause: document.errors[0] });
  }
  if (!isMap(document.contents)) throw new Error('frontmatter must be a mapping');
  const seen = new Set<string>();
  const knownFields = new Set(['name', 'description', 'allowed-tools', 'license', 'compatibility', 'metadata']);
  for (const pair of document.contents.items) {
    if (!isScalar(pair.key) || typeof pair.key.value !== 'string') {
      throw new Error('frontmatter field names must be strings');
    }
    let field = pair.key.value;
    if (field === 'allowed_tools') field = 'allowed-tools';
    if (!knownFields.has(field)) continue;
    if (seen.has(field)) throw new Error('frontmatter field ' + JSON.stringify(field) + ' is repeated');
    seen.add(field);
    const value = pair.value;
    // Optional null fields have the SDK's absent-field meaning. Null array
    // entries are handled separately and are ignored below.
    if (isScalar(value) && value.value === null && field !== 'name' && field !== 'description') continue;
    switch (field) {
      case 'name':
      case 'description':
      case 'license':
      case 'compatibility':
        if (!isScalar(value) || typeof value.value !== 'string') {
          throw new Error('frontmatter field ' + JSON.stringify(field) + ' must be a string');
        }
        break;
      case 'allowed-tools': {
        if (isScalar(value)) {
          if (typeof value.value !== 'string') {
            throw new Error('frontmatter field "allowed-tools" must be a string or string array');
          }
        } else if (isSeq(value)) {
          for (const item of value.items) {
            if (isScalar(item) && item.value === null) continue;
            if (!isScalar(item) || typeof item.value !== 'string') {
              throw new Error('frontmatter field "allowed-tools" must contain only strings');
            }
          }
        } else {
          throw new Error('frontmatter field "allowed-tools" must be a string or string array');
        }
        break;
      }
      case 'metadata': {
        if (!isMap(value)) throw new Error('frontmatter field "metadata" must be a string mapping');
        const metadataKeys = new Set<string>();
        for (const metadataPair of value.items) {
          if (!isScalar(metadataPair.key) || typeof metadataPair.key.value !== 'string') {
            throw new Error('frontmatter metadata keys must be strings');
          }
          const key = metadataPair.key.value;
          if (metadataKeys.has(key)) throw new Error('frontmatter metadata key ' + JSON.stringify(key) + ' is repeated');
          metadataKeys.add(key);
          if (!isScalar(metadataPair.value) || typeof metadataPair.value.value !== 'string') {
            throw new Error('frontmatter metadata value ' + JSON.stringify(key) + ' must be a string');
          }
        }
        break;
      }
    }
  }
}

async function skillsRoot(workspaceDir: string, signal?: AbortSignal): Promise<string | undefined> {
  const workspaceInfo = await lstatNoFollow(workspaceDir, signal);
  if (!workspaceInfo || workspaceInfo.isSymbolicLink() || !workspaceInfo.isDirectory()) {
    throw new Error('the workspace root is not a real directory');
  }
  const workspaceReal = await withinSignal(realpath(workspaceDir), signal);
  const agents = join(workspaceReal, '.agents');
  const agentsInfo = await lstatNoFollow(agents, signal);
  if (!agentsInfo) return undefined;
  if (agentsInfo.isSymbolicLink()) {
    throw new Error('.agents must be a real directory without symbolic links');
  }
  // A regular file at .agents (or at .agents/skills) is ordinary user content,
  // not a skills directory. It must not prevent an otherwise valid agent from
  // starting; only real symlinks are security errors.
  if (!agentsInfo.isDirectory()) return undefined;
  const skills = join(agents, 'skills');
  const skillsInfo = await lstatNoFollow(skills, signal);
  if (!skillsInfo) return undefined;
  if (skillsInfo.isSymbolicLink()) {
    throw new Error('.agents/skills must be a real directory without symbolic links');
  }
  if (!skillsInfo.isDirectory()) return undefined;
  const skillsReal = await withinSignal(realpath(skills), signal);
  if (skillsReal !== workspaceReal && !skillsReal.startsWith(workspaceReal + sep)) {
    throw new Error('.agents/skills escapes the attempt workspace');
  }
  return skillsReal;
}

// Discover immediate child skill directories, rather than using a directory
// loader that silently skips malformed skills. The SDK parser supplies YAML
// frontmatter handling; strict validation and the filesystem checks here make
// every discovered skill fail closed before the agent is constructed.
export async function loadAgentSkills(workspaceDir: string, parentSignal?: AbortSignal): Promise<AgentSkill[]> {
  if (!workspaceDir) return [];
  const root = await skillsRoot(workspaceDir, parentSignal);
  if (!root) return [];
  const names = await withinSignal(readdir(root), parentSignal);
  const loaded: AgentSkill[] = [];
  const seen = new Map<string, string>();
  for (const name of names.sort()) {
    const directory = join(root, name);
    const relative = factorySkillsDirectory + '/' + name;
    const info = await lstatNoFollow(directory, parentSignal);
    if (info?.isSymbolicLink()) throw invalidSkill(relative, new Error('skill directory is a symbolic link'));
    if (!info || !info.isDirectory()) continue;
    try {
      await assertNoLinks(directory, parentSignal);
      const definition = join(directory, 'SKILL.md');
      const definitionInfo = await lstatNoFollow(definition, parentSignal);
      if (!definitionInfo) throw new Error('SKILL.md is missing');
      if (definitionInfo.isSymbolicLink() || !definitionInfo.isFile()) {
        throw new Error('SKILL.md must be a regular file without symbolic links');
      }
      const content = await readWorkspaceFile(definition, parentSignal);
      // Validate raw YAML types before the SDK can stringify scalar values or
      // array entries. This keeps TypeScript aligned with the Go validator.
      await validateRawSkillFrontmatter(content);
      // Import lazily so a workspace with no skills retains the old startup
      // path and does not need the optional skill parser at all.
      const { Skill } = await import('@strands-agents/sdk/vended-plugins/skills');
      const parsed = Skill.fromContent(content, { strict: true, path: directory });
      if (!validSkillName(parsed.name, name)) {
        throw new Error('frontmatter name must be a valid agentskills.io name matching the directory');
      }
      if (!parsed.description.trim() || parsed.description.length > 1024) {
        throw new Error('description must be non-empty and at most 1024 characters');
      }
      if (parsed.compatibility !== undefined && (!parsed.compatibility.trim() || parsed.compatibility.length > 500)) {
        throw new Error('compatibility must be non-empty and at most 500 characters');
      }
      if (Object.values(parsed.metadata).some((value) => typeof value !== 'string')) {
        throw new Error('metadata values must be strings');
      }
      const previous = seen.get(parsed.name);
      if (previous) throw new Error('duplicate skill name ' + parsed.name + ' in ' + previous + ' and ' + relative);
      seen.set(parsed.name, relative);
      loaded.push({
        name: parsed.name,
        description: parsed.description,
        instructions: parsed.instructions,
        allowedTools: [...(parsed.allowedTools ?? [])],
        directory,
        skill: parsed,
      });
    } catch (error) {
      throw invalidSkill(relative, error);
    }
  }
  return loaded;
}

export async function createAgentSkillsPlugin(skills: readonly AgentSkill[]): Promise<AgentSkills | undefined> {
  if (skills.length === 0) return undefined;
  const { AgentSkills } = await import('@strands-agents/sdk/vended-plugins/skills');
  return new AgentSkills({
    skills: skills.map((skill) => skill.skill),
    strict: true,
  });
}

export function agentSkillSystemPrompt(skills: readonly AgentSkill[]): string {
  if (skills.length === 0) return '';
  const sections = skills.map((skill) => {
    const lines = [
      '### Agent skill: ' + skill.name,
      'Description: ' + skill.description,
      'Skill directory: .agents/skills/' + skill.name,
    ];
    if (skill.allowedTools.length > 0) lines.push('Allowed tools: ' + skill.allowedTools.join(', '));
    lines.push('Instructions:', skill.instructions || 'No additional instructions.');
    return lines.join('\n');
  });
  return '\n\n## Loaded agent skills\n\n' + sections.join('\n\n');
}

export function createWorkspaceTools(root: string, parentSignal?: AbortSignal): ToolList {
  if (!root) return [];
  const safe = async (filePath: string, createParent = false): Promise<string> => {
    if (filePath.startsWith('/') || filePath.includes('\0')) throw new Error('workspace paths must be relative');
    const rootReal = await withinSignal(realpath(root), parentSignal);
    const rootInfo = await lstatNoFollow(rootReal, parentSignal);
    if (!rootInfo || rootInfo.isSymbolicLink() || !rootInfo.isDirectory()) {
      throw new Error('the workspace root is not a real directory');
    }
    const target = resolve(root, filePath);
    if (target !== root && !target.startsWith(root + sep)) throw new Error('workspace path escapes its prefix');
    const parts = target === root ? [] : target.slice(root.length + 1).split(sep);
    let current = rootReal;
    // Check every existing parent with lstat. A missing parent is not a reason
    // to call realpath on a dangling link: for reads we return the confined
    // missing path, and for writes we create each directory one at a time.
    const parentParts = parts.slice(0, -1);
    for (let index = 0; index < parentParts.length; index += 1) {
      current = join(current, parentParts[index]);
      let info = await lstatNoFollow(current, parentSignal);
      if (!info) {
        if (!createParent) return join(current, ...parts.slice(index + 1));
        await withinSignal(mkdir(current), parentSignal);
        info = await lstatNoFollow(current, parentSignal);
      }
      if (!info || info.isSymbolicLink()) throw new Error('workspace path crosses a symbolic link');
      if (!info.isDirectory()) throw new Error('workspace path crosses a non-directory');
    }
    if (parts.length === 0) return current;
    const final = join(current, parts[parts.length - 1]);
    const info = await lstatNoFollow(final, parentSignal);
    if (info?.isSymbolicLink()) throw new Error('workspace paths may not contain symbolic links, including dangling links');
    if (info && !info.isDirectory() && info.nlink > 1) throw new Error('workspace paths may not contain hard links');
    return final;
  };
  const read = tool({
    name: 'read_workspace_file',
    description: 'Read a text file from this attempt workspace.',
    inputSchema: z.object({ path: z.string().min(1) }),
    callback: async ({ path }) => await readWorkspaceFile(await safe(path), parentSignal),
  });
  const write = tool({
    name: 'write_workspace_file',
    description: 'Write a text file to this attempt workspace.',
    inputSchema: z.object({ path: z.string().min(1), content: z.string() }),
    callback: async ({ path, content }) => {
      const target = await safe(path, true);
      await writeWorkspaceFile(target, content, parentSignal);
      return 'wrote ' + path;
    },
  });
  return [read, write];
}
