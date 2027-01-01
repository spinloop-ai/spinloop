// spinloop-managed by spinloop runtime deploy.
import { constants, type Stats } from 'node:fs';
import { lstat, mkdir, mkdtemp, open, readdir, readFile, realpath, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve, sep } from 'node:path';
import { GetObjectCommand, PutObjectCommand, S3Client } from '@aws-sdk/client-s3';
import { tool, type ToolList } from '@strands-agents/sdk';
import { c as createTar, x as extractTar } from 'tar';
import { z } from 'zod';
import { workspaceExcludes } from './config.js';
import { joinS3Key, parseS3Location, stagingSnapshotKey, stagingWorkspaceLocation, workspaceBucketAndPrefix } from './keys.js';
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

function rejectArchiveEntry(entry: unknown): void {
  const type = (entry as { type?: unknown } | null)?.type;
  if (type === 'SymbolicLink' || type === 'Link') {
    throw new Error('workspace snapshots may not contain symbolic or hard links');
  }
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
        await withinSignal(extractTar({ file: archive, cwd: dir, gzip: true, strict: true, preservePaths: false, unlink: true,
          filter: (_path, entry) => {
            rejectArchiveEntry(entry);
            return true;
          },
          onentry: (entry) => rejectArchiveEntry(entry),
        }), parentSignal);
        await assertNoLinks(dir, parentSignal);
      } catch (error) {
        if (!missingObject(error)) throw error;
      }
    }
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
            type EntryStat = { isDirectory?: () => boolean; isSymbolicLink?: () => boolean; type?: string; nlink?: number };
            const excluded = (filePath: string, stat: EntryStat): boolean => {
              const parts = filePath.split('/').filter((part) => part && part !== '.');
              const directory = typeof stat.isDirectory === 'function' ? stat.isDirectory() : stat.type === 'Directory';
              const directories = directory ? parts : parts.slice(0, -1);
              return directories.some((part) => configured.some((pattern) => excludeMatch(pattern, part)));
            };
            try {
              await assertNoLinks(dir, signal);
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
