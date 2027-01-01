// @ts-nocheck
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { cp, mkdir, mkdtemp, readFile, rm, symlink, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { c as createTar, x as extractTar } from 'tar';
import { prepareWorkspace } from '../workspace.ts';

const root = await mkdtemp(join(tmpdir(), 'spinloop-context-test-'));
const snapshotSource = join(root, 'snapshot');
const contextSource = join(root, 'context');
await mkdir(join(snapshotSource, '.agents/skills/user'), { recursive: true });
await mkdir(join(snapshotSource, '.spinloop/context/user'), { recursive: true });
await mkdir(join(snapshotSource, '.spinloop/other'), { recursive: true });
await writeFile(join(snapshotSource, '.agents/skills/user/SKILL.md'), 'user skill');
await writeFile(join(snapshotSource, '.agents/user.txt'), 'user agents file');
await writeFile(join(snapshotSource, '.spinloop/context/user/file.txt'), 'user context file');
await writeFile(join(snapshotSource, '.spinloop/other/file.txt'), 'other spinloop file');
await writeFile(join(snapshotSource, 'user.txt'), 'user file');
await mkdir(join(contextSource, '.spinloop/context/selected'), { recursive: true });
await mkdir(join(contextSource, '.agents/skills/selected/references'), { recursive: true });
await writeFile(join(contextSource, '.spinloop/context/selected/file.txt'), 'selected repository');
await writeFile(join(contextSource, '.agents/skills/selected/SKILL.md'), '---\nname: selected\ndescription: Selected skill\n---\nUse the selected skill.\n');
await writeFile(join(contextSource, '.agents/skills/selected/references/ref.txt'), 'reference');
await writeFile(join(contextSource, '.spinloop/context/selected/.env.example'), 'SAFE=1\n');
await mkdir(join(contextSource, '.spinloop/context/selected/.docker'), { recursive: true });
await writeFile(join(contextSource, '.spinloop/context/selected/.docker/other.txt'), 'ordinary docker file');
await mkdir(join(contextSource, '.spinloop/context/selected/.cargo'), { recursive: true });
await writeFile(join(contextSource, '.spinloop/context/selected/.cargo/config.toml'), 'ordinary cargo config');
await writeFile(join(contextSource, '.spinloop/context/selected/.gitmodules'), [
  '[submodule "safe-scp"]',
  '  path = safe-scp',
  '  url = git@github.com:owner/safe-scp.git',
  '[submodule "safe-ssh"]',
  '  url = ssh://git@github.com/owner/safe-ssh.git',
  '[submodule "safe-https"]',
  '  url = https://github.com/owner/safe-https.git',
  '[submodule "safe-encoded"]',
  '  url = ssh://g%69t@github.com/owner/safe-encoded.git',
  '',
].join('\n'));

// These objects use the same field order as Go's ContextItem/ContextSkill
// structs. The values are ASCII-only, so JSON.stringify is also the canonical
// encoding/json representation for this fixture.
const manifestItems = [
  {
    id: 'selected', kind: 'repo', source: 'owner/repo', commit: 'abc123',
    destination: '.spinloop/context/selected', contentHash: 'repo-content',
  },
  {
    id: 'skills', kind: 'skill', source: 'owner/repo', destination: '.agents/skills',
    contentHash: 'skills-content',
    skills: [{
      name: 'selected', path: 'skills/selected', destination: '.agents/skills/selected',
      contentHash: 'skill-content',
    }],
  },
];
function manifestForItems(items) {
  return { items, hash: createHash('sha256').update(JSON.stringify(items)).digest('hex') };
}
function repoItemWithPath(path, source = 'owner/repo', repository) {
  const item = { id: 'selected', kind: 'repo', source };
  if (repository) item.repository = repository;
  if (path) item.path = path;
  return Object.assign(item, {
    commit: 'abc123', destination: '.spinloop/context/selected', contentHash: 'repo-content',
  });
}
const manifest = manifestForItems(manifestItems);
await writeFile(join(contextSource, 'context-manifest.json'), JSON.stringify(manifest));

async function makeArchive(source, name, files = ['.']) {
  const file = join(root, name);
  await createTar({ file, cwd: source, gzip: true, follow: false, preservePaths: true }, files);
  return readFile(file);
}
async function contextVariant(name, mutate) {
  const source = join(root, name);
  await cp(contextSource, source, { recursive: true });
  await mutate(source);
  return makeArchive(source, name + '.tar.gz');
}
function digest(bytes) {
  return createHash('sha256').update(bytes).digest('hex');
}

const snapshotBytes = await makeArchive(snapshotSource, 'snapshot.tar.gz');
let contextBytes = await makeArchive(contextSource, 'context.tar.gz');
let contextHash = digest(contextBytes);
const snapshotKey = 'workspaces/items/item-context.tar.gz';
const contextKey = 'workspaces/attempts/attempt-context/context.tar.gz';
let uploaded;
globalThis.__s3Send = async (command) => {
  if (command.operation === 'GetObject' && command.input.Key === snapshotKey) {
    return { Body: { transformToByteArray: async () => snapshotBytes } };
  }
  if (command.operation === 'GetObject' && command.input.Key === contextKey) {
    return { Body: { transformToByteArray: async () => contextBytes } };
  }
  if (command.operation === 'PutObject') {
    uploaded = command.input.Body;
    return {};
  }
  throw new Error('unexpected S3 request: ' + command.operation + ' ' + command.input.Key);
};
const input = {
  attemptId: 'attempt-context', claim: 'claim-context', prompt: 'p', itemId: 'item-context',
  workspaceBucket: 'workspaces', workspacePrefix: 'workspaces',
  contextBundle: 's3://workspaces/' + contextKey, contextHash,
  contextManifestHash: manifest.hash,
};

async function useContext(bytes) {
  contextBytes = bytes;
  contextHash = digest(bytes);
}
async function expectContextRejection(bytes, pattern, extra = {}) {
  await useContext(bytes);
  await assert.rejects(prepareWorkspace({
    ...input, ...extra, contextHash: extra.contextHash ?? digest(bytes),
  }, undefined, { pointer: true, location: '' }), pattern);
}

const prepared = await prepareWorkspace(input);
assert.equal(await readFile(join(prepared.dir, '.spinloop/context/selected/file.txt'), 'utf8'), 'selected repository');
assert.equal(await readFile(join(prepared.dir, '.spinloop/context/selected/.env.example'), 'utf8'), 'SAFE=1\n');
assert.equal(await readFile(join(prepared.dir, '.spinloop/context/selected/.docker/other.txt'), 'utf8'), 'ordinary docker file');
assert.equal(await readFile(join(prepared.dir, '.spinloop/context/selected/.cargo/config.toml'), 'utf8'), 'ordinary cargo config');
assert.match(await readFile(join(prepared.dir, '.spinloop/context/selected/.gitmodules'), 'utf8'), /safe-https/);
assert.equal(await readFile(join(prepared.dir, '.agents/skills/selected/references/ref.txt'), 'utf8'), 'reference');
assert.equal(await readFile(join(prepared.dir, '.spinloop/context/user/file.txt'), 'utf8'), 'user context file');
await assert.rejects(readFile(join(prepared.dir, 'context-manifest.json')), /ENOENT/);
await prepared.sync();
const syncDir = join(root, 'synced');
await mkdir(syncDir);
// The upload body is the exact archive bytes; write it before reading it.
await writeFile(join(root, 'sync.tar.gz'), uploaded);
await extractTar({ file: join(root, 'sync.tar.gz'), cwd: syncDir, gzip: true });
await assert.rejects(readFile(join(syncDir, '.spinloop/context/selected/file.txt')), /ENOENT/);
await assert.rejects(readFile(join(syncDir, '.agents/skills/selected/SKILL.md')), /ENOENT/);
await assert.rejects(readFile(join(syncDir, 'context-manifest.json')), /ENOENT/);
assert.equal(await readFile(join(syncDir, '.agents/skills/user/SKILL.md'), 'utf8'), 'user skill');
assert.equal(await readFile(join(syncDir, '.agents/user.txt'), 'utf8'), 'user agents file');
assert.equal(await readFile(join(syncDir, '.spinloop/context/user/file.txt'), 'utf8'), 'user context file');
assert.equal(await readFile(join(syncDir, '.spinloop/other/file.txt'), 'utf8'), 'other spinloop file');
assert.equal(await readFile(join(syncDir, 'user.txt'), 'utf8'), 'user file');
await prepared.cleanup();

// Metadata is required even when the optional manifest identity is omitted.
await useContext(await makeArchive(contextSource, 'context-without-identity.tar.gz'));
const withoutIdentity = await prepareWorkspace({
  ...input, contextHash, contextManifestHash: undefined,
}, undefined, { pointer: true, location: '' });
await withoutIdentity.cleanup();

// The Go producer writes file entries without explicit directory headers.
const filesOnlyBytes = await makeArchive(contextSource, 'context-files-only.tar.gz', [
  'context-manifest.json',
  '.spinloop/context/selected/file.txt',
  '.agents/skills/selected/SKILL.md',
  '.agents/skills/selected/references/ref.txt',
]);
await useContext(filesOnlyBytes);
const filesOnly = await prepareWorkspace({
  ...input, contextHash, contextManifestHash: manifest.hash,
}, undefined, { pointer: true, location: '' });
assert.equal(await readFile(join(filesOnly.dir, '.spinloop/context/selected/file.txt'), 'utf8'), 'selected repository');
assert.equal(await readFile(join(filesOnly.dir, '.agents/skills/selected/SKILL.md'), 'utf8'), '---\nname: selected\ndescription: Selected skill\n---\nUse the selected skill.\n');
await filesOnly.cleanup();
await useContext(await makeArchive(contextSource, 'context-valid-again.tar.gz'));
await expectContextRejection(contextBytes, /manifest hash mismatch/, { contextManifestHash: '0'.repeat(64) });
await expectContextRejection(contextBytes, /hash mismatch/, { contextHash: '0'.repeat(64) });
await assert.rejects(prepareWorkspace({
  ...input, contextBundle: undefined, contextHash: undefined,
}, undefined, { pointer: true, location: '' }), /contextManifestHash requires a contextBundle/);

await assert.rejects(prepareWorkspace({
  ...input, contextBundle: 's3://workspaces/workspaces/attempts/another-attempt/context.tar.gz',
}, undefined, { pointer: true, location: '' }), /not scoped to this attempt/);
await assert.rejects(prepareWorkspace({
  ...input, contextBundle: 's3://workspaces/workspaces/other/context.tar.gz',
}, undefined, { pointer: true, location: '' }), /not scoped to this attempt/);

const badMetadata = await contextVariant('bad-metadata', async (source) => {
  await writeFile(join(source, 'context-manifest.json'), JSON.stringify({ ...manifest, hash: '0'.repeat(64) }));
});
await expectContextRejection(badMetadata, /manifest hash/);
const missingMetadata = await contextVariant('missing-metadata', async (source) => {
  await rm(join(source, 'context-manifest.json'));
});
await expectContextRejection(missingMetadata, /metadata/);
const emptySelection = await contextVariant('empty-selection', async (source) => {
  await writeFile(join(source, 'context-manifest.json'), JSON.stringify({ items: [], hash: '0'.repeat(64) }));
});
await expectContextRejection(emptySelection, /metadata is invalid/);
const missingExpected = await contextVariant('missing-expected', async (source) => {
  await rm(join(source, '.agents/skills/selected'), { recursive: true });
});
await expectContextRejection(missingExpected, /missing expected context root/);
const digestOnlySource = join(root, 'digest-only');
await mkdir(digestOnlySource, { recursive: true });
await writeFile(join(digestOnlySource, 'context-manifest.json'), JSON.stringify(manifest));
await expectContextRejection(await makeArchive(digestOnlySource, 'digest-only.tar.gz'), /missing expected context root/);

for (const [name, path, pattern] of [
  ['top-level-env', '.env', /credential|outside the manifest layout/i],
  ['top-level-git', '.git/config', /credential|Git|outside the manifest layout/i],
  ['arbitrary-file', 'arbitrary.txt', /outside the manifest layout/],
  ['nested-credential', '.spinloop/context/selected/.env', /credential/],
  ['nested-git', '.spinloop/context/selected/.git/config', /credential|Git/],
  ['docker-config', '.spinloop/context/selected/.docker/config.json', /credential/],
  ['gitconfig', '.spinloop/context/selected/.gitconfig', /credential/],
  ['aws-credentials', '.spinloop/context/selected/.aws/credentials', /credential/],
  ['ssh-config', '.spinloop/context/selected/.ssh/config', /credential/],
  ['git-credentials', '.spinloop/context/selected/.git-credentials', /credential/],
  ['netrc', '.spinloop/context/selected/.netrc', /credential/],
  ['npmrc', '.spinloop/context/selected/.npmrc', /credential/],
  ['pypirc', '.spinloop/context/selected/.pypirc', /credential/],
  ['cargo-credentials', '.spinloop/context/selected/.cargo/credentials', /credential/],
  ['cargo-credentials-toml', '.spinloop/context/selected/.cargo/credentials.toml', /credential/],
]) {
  const bytes = await contextVariant(name, async (source) => {
    const target = join(source, path);
    await mkdir(join(target, '..'), { recursive: true });
    await writeFile(target, 'not context content');
  });
  await expectContextRejection(bytes, pattern);
}

for (const [name, content] of [
  ['gitmodules-https-userinfo', '[submodule "bad"]\n  url = "https://user:token@github.com/owner/repo.git"\n'],
  ['gitmodules-scp-user', '[submodule "bad"]\n  url = alice@github.com:owner/repo.git\n'],
  ['gitmodules-ssh-password', '[submodule "bad"]\n  url = ssh://git:secret@github.com/owner/repo.git\n'],
]) {
  const bytes = await contextVariant(name, async (source) => {
    await writeFile(join(source, '.spinloop/context/selected/.gitmodules'), content);
  });
  await expectContextRejection(bytes, /credential-bearing \.gitmodules/);
}

// Credential policy also retains the identity of an explicitly selected
// source root, even though its files have a different destination prefix.
const awsRootManifest = manifestForItems([repoItemWithPath('.aws'), manifestItems[1]]);
const awsRootBytes = await contextVariant('selected-aws-root', async (source) => {
  await writeFile(join(source, 'context-manifest.json'), JSON.stringify(awsRootManifest));
});
await expectContextRejection(awsRootBytes, /credential/, { contextManifestHash: awsRootManifest.hash });

const dockerRootManifest = manifestForItems([repoItemWithPath('.docker'), manifestItems[1]]);
const dockerRootBytes = await contextVariant('selected-docker-root', async (source) => {
  await writeFile(join(source, '.spinloop/context/selected/config.json'), '{}');
  await writeFile(join(source, 'context-manifest.json'), JSON.stringify(dockerRootManifest));
});
await expectContextRejection(dockerRootBytes, /credential/, { contextManifestHash: dockerRootManifest.hash });
const safeDockerRootBytes = await contextVariant('selected-safe-docker-root', async (source) => {
  await writeFile(join(source, 'context-manifest.json'), JSON.stringify(dockerRootManifest));
});
await useContext(safeDockerRootBytes);
const safeDockerRoot = await prepareWorkspace({
  ...input, contextHash, contextManifestHash: dockerRootManifest.hash,
}, undefined, { pointer: true, location: '' });
await safeDockerRoot.cleanup();

for (const [name, source, repository] of [
  ['empty-aws-repository', 'owner/.aws', 'https://github.com/owner/.aws.git'],
  ['empty-aws-source', 'owner/.aws', undefined],
]) {
  const emptyAwsManifest = manifestForItems([repoItemWithPath('', source, repository), manifestItems[1]]);
  const emptyAwsBytes = await contextVariant(name, async (sourceDir) => {
    await writeFile(join(sourceDir, '.spinloop/context/selected/config'), 'aws config');
    await writeFile(join(sourceDir, 'context-manifest.json'), JSON.stringify(emptyAwsManifest));
  });
  await expectContextRejection(emptyAwsBytes, /credential/, { contextManifestHash: emptyAwsManifest.hash });
}

const dotAwsManifest = manifestForItems([
  repoItemWithPath('.', 'owner/.aws', 'https://github.com/owner/.aws.git'), manifestItems[1],
]);
const dotAwsBytes = await contextVariant('dot-aws-root', async (sourceDir) => {
  await writeFile(join(sourceDir, 'context-manifest.json'), JSON.stringify(dotAwsManifest));
});
await expectContextRejection(dotAwsBytes, /non-canonical|selected path/, { contextManifestHash: dotAwsManifest.hash });

const ordinaryRootManifest = manifestForItems([
  repoItemWithPath('', 'owner/repo', 'https://github.com/owner/repo.git'), manifestItems[1],
]);
const ordinaryRootBytes = await contextVariant('ordinary-root', async (sourceDir) => {
  await writeFile(join(sourceDir, '.spinloop/context/selected/config'), 'ordinary config');
  await writeFile(join(sourceDir, 'context-manifest.json'), JSON.stringify(ordinaryRootManifest));
});
await useContext(ordinaryRootBytes);
const ordinaryRoot = await prepareWorkspace({
  ...input, contextHash, contextManifestHash: ordinaryRootManifest.hash,
}, undefined, { pointer: true, location: '' });
assert.equal(await readFile(join(ordinaryRoot.dir, '.spinloop/context/selected/config'), 'utf8'), 'ordinary config');
await ordinaryRoot.cleanup();

const unsafeSource = join(root, 'unsafe');
await cp(contextSource, unsafeSource, { recursive: true });
await symlink(join(root, 'outside'), join(unsafeSource, 'escape'), 'dir');
await expectContextRejection(await makeArchive(unsafeSource, 'unsafe.tar.gz'), /symbolic|link|unsafe/i);

const traversalSource = join(root, 'traversal-source');
await cp(contextSource, traversalSource, { recursive: true });
await writeFile(join(root, 'outside.txt'), 'must not escape');
const traversalArchive = join(root, 'traversal.tar.gz');
await createTar({ file: traversalArchive, cwd: traversalSource, gzip: true, preservePaths: true }, ['context-manifest.json', '../outside.txt']);
await expectContextRejection(await readFile(traversalArchive), /dot path|unsafe|escape/i);

await rm(root, { recursive: true, force: true });
