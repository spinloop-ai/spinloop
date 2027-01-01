// @ts-nocheck
import assert from 'node:assert/strict';
import { mkdir, mkdtemp, rm, symlink, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { agentSkillSystemPrompt, createAgentSkillsPlugin, loadAgentSkills } from '../workspace.ts';

const root = await mkdtemp(join(tmpdir(), 'spinloop-skills-test-'));
assert.deepEqual(await loadAgentSkills(root), [], 'an absent skills directory is a no-op');
assert.equal(agentSkillSystemPrompt([]), '');

const valid = join(root, 'valid');
await mkdir(join(valid, '.agents/skills/demo/references'), { recursive: true });
await writeFile(join(valid, '.agents/skills/demo/SKILL.md'), [
  '---',
  'name: demo',
  'description: Demonstrates a skill and when to use it.',
  'allowed-tools: Read Write',
  '---',
  '# Demo',
  'Follow these instructions.',
  '',
].join('\n'));
await writeFile(join(valid, '.agents/skills/demo/references/ref.txt'), 'reference');
const skills = await loadAgentSkills(valid);
assert.equal(skills.length, 1);
assert.equal(skills[0].name, 'demo');
assert.equal(skills[0].instructions, '# Demo\nFollow these instructions.');
assert.deepEqual(skills[0].allowedTools, ['Read', 'Write']);
const prompt = agentSkillSystemPrompt(skills);
assert.match(prompt, /Follow these instructions/);
assert.match(prompt, /Allowed tools: Read, Write/);
assert.match(prompt, /\.agents\/skills\/demo/);

const plugin = await createAgentSkillsPlugin(skills);
assert.ok(plugin, 'skills must register the Strands AgentSkills plugin');
const activationTools = plugin.getTools().filter((candidate) => candidate.name === 'skills');
assert.equal(activationTools.length, 1, 'the plugin must expose its skills activation tool');
const available = await plugin.getAvailableSkills();
assert.equal(available.length, 1);
assert.equal(available[0], skills[0].skill, 'the parsed Skill instance must reach the plugin');
const activated = await activationTools[0].invoke({ skill_name: 'demo' }, {
  agent: { appState: new Map(), sandbox: { listFiles: async () => [] } },
});
assert.match(activated, /Follow these instructions/);
assert.equal(await createAgentSkillsPlugin([]), undefined, 'no skills retains the no-plugin startup path');

const validTypes = join(root, 'valid-types');
const validTypeDefinitions = [
  ['array-tools', [
    '---',
    'name: array-tools',
    'description: Valid array and optional fields.',
    'allowed-tools: [Read, Write, null, "2"]',
    'license: Apache-2.0',
    'compatibility: Linux',
    'metadata:',
    '  author: example',
    '  version: "1.0"',
    '---',
    'Instructions.',
    '',
  ].join('\n')],
  ['alias-tools', [
    '---',
    'name: alias-tools',
    'description: Valid alias and null optional fields.',
    'allowed_tools: Read Write',
    'license: null',
    'compatibility: null',
    'metadata: null',
    '---',
    'Instructions.',
    '',
  ].join('\n')],
  ['null-tools', [
    '---',
    'name: null-tools',
    'description: Valid null allowed tools.',
    'allowed-tools: null',
    'license: null',
    'compatibility: null',
    'metadata: null',
    '---',
    'Instructions.',
    '',
  ].join('\n')],
];
for (const [name, definition] of validTypeDefinitions) {
  await mkdir(join(validTypes, '.agents/skills', name), { recursive: true });
  await writeFile(join(validTypes, '.agents/skills', name, 'SKILL.md'), definition);
}
const typedSkills = await loadAgentSkills(validTypes);
const typedByName = new Map(typedSkills.map((skill) => [skill.name, skill]));
assert.deepEqual(typedByName.get('array-tools').allowedTools, ['Read', 'Write', '2']);
assert.equal(typedByName.get('array-tools').skill.license, 'Apache-2.0');
assert.equal(typedByName.get('array-tools').skill.compatibility, 'Linux');
assert.deepEqual(typedByName.get('array-tools').skill.metadata, { author: 'example', version: '1.0' });
assert.deepEqual(typedByName.get('alias-tools').allowedTools, ['Read', 'Write']);
assert.equal(typedByName.get('alias-tools').skill.license, undefined);
assert.equal(typedByName.get('alias-tools').skill.compatibility, undefined);
assert.deepEqual(typedByName.get('null-tools').allowedTools, []);

for (const [name, definition] of [
  ['missing-description', '---\nname: missing-description\n---\nInstructions.\n'],
  ['Bad_Name', '---\nname: Bad_Name\ndescription: Invalid name.\n---\nInstructions.\n'],
  ['missing-file', undefined],
]) {
  const workspace = join(root, name);
  await mkdir(join(workspace, '.agents/skills', name), { recursive: true });
  if (definition !== undefined) await writeFile(join(workspace, '.agents/skills', name, 'SKILL.md'), definition);
  await assert.rejects(loadAgentSkills(workspace), new RegExp('invalid skill .*' + name));
}

for (const [name, definition, field] of [
  ['numeric-tools', '---\nname: numeric-tools\ndescription: test\nallowed-tools: 123\n---\nInstructions.\n', 'allowed-tools'],
  ['numeric-tool-entry', '---\nname: numeric-tool-entry\ndescription: test\nallowed-tools: [Read, 2]\n---\nInstructions.\n', 'allowed-tools'],
  ['numeric-alias-tools', '---\nname: numeric-alias-tools\ndescription: test\nallowed_tools: [Read, 2]\n---\nInstructions.\n', 'allowed-tools'],
  ['numeric-metadata', '---\nname: numeric-metadata\ndescription: test\nmetadata:\n  version: 1\n---\nInstructions.\n', 'metadata'],
  ['numeric-metadata-key', '---\nname: numeric-metadata-key\ndescription: test\nmetadata:\n  1: value\n---\nInstructions.\n', 'metadata'],
  ['null-metadata-value', '---\nname: null-metadata-value\ndescription: test\nmetadata:\n  version: null\n---\nInstructions.\n', 'metadata'],
  ['numeric-license', '---\nname: numeric-license\ndescription: test\nlicense: 123\n---\nInstructions.\n', 'license'],
  ['numeric-compatibility', '---\nname: numeric-compatibility\ndescription: test\ncompatibility: 123\n---\nInstructions.\n', 'compatibility'],
  ['sequence-compatibility', '---\nname: sequence-compatibility\ndescription: test\ncompatibility: [linux]\n---\nInstructions.\n', 'compatibility'],
]) {
  const workspace = join(root, name);
  await mkdir(join(workspace, '.agents/skills', name), { recursive: true });
  await writeFile(join(workspace, '.agents/skills', name, 'SKILL.md'), definition);
  await assert.rejects(loadAgentSkills(workspace), new RegExp('invalid skill .*' + name + '.*' + field));
}

const escaping = join(root, 'escaping');
const outside = join(root, 'outside');
await mkdir(join(escaping, '.agents/skills'), { recursive: true });
await mkdir(outside, { recursive: true });
await symlink(outside, join(escaping, '.agents/skills/escape'), 'dir');
await assert.rejects(loadAgentSkills(escaping), /invalid skill .*escape.*symbolic link/i);

const nested = join(root, 'nested');
await mkdir(join(nested, '.agents/skills/demo'), { recursive: true });
await writeFile(join(nested, '.agents/skills/demo/SKILL.md'), '---\nname: demo\ndescription: Valid metadata.\n---\nInstructions.\n');
await symlink(outside, join(nested, '.agents/skills/demo/reference'), 'dir');
await assert.rejects(loadAgentSkills(nested), /invalid skill .*demo.*symbolic link/i);

const agentsFile = join(root, 'agents-file');
await mkdir(agentsFile, { recursive: true });
await writeFile(join(agentsFile, '.agents'), 'ordinary user file');
assert.deepEqual(await loadAgentSkills(agentsFile), [], 'a regular .agents file means no skills directory');

const skillsFile = join(root, 'skills-file');
await mkdir(join(skillsFile, '.agents'), { recursive: true });
await writeFile(join(skillsFile, '.agents/skills'), 'ordinary user file');
assert.deepEqual(await loadAgentSkills(skillsFile), [], 'a regular .agents/skills file means no skills directory');

const agentsLink = join(root, 'agents-link');
await mkdir(agentsLink, { recursive: true });
await symlink(outside, join(agentsLink, '.agents'), 'dir');
await assert.rejects(loadAgentSkills(agentsLink), /\.agents.*symbolic link/i);

const skillsLink = join(root, 'skills-link');
await mkdir(join(skillsLink, '.agents'), { recursive: true });
await symlink(outside, join(skillsLink, '.agents/skills'), 'dir');
await assert.rejects(loadAgentSkills(skillsLink), /\.agents\/skills.*symbolic link/i);

await rm(root, { recursive: true, force: true });
