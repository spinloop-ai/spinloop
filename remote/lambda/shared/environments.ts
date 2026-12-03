/**
 * Environments: the per-instance layer on top of the control-plane stack. The shared
 * stack (deployed once by `spinloop cloud bootstrap`) holds the Lambdas, the
 * weights bucket, roles and the VPC; an environment is created by the deploy
 * Lambda on demand and owns everything specific to one endpoint — its Elastic
 * IP (stable address), its security group (per-env allowed CIDR), its API-key
 * secret, and its deploy-config SSM parameter.
 *
 * Everything is keyed by the environment name, carried on resources as tags
 * (or encoded in names for the secret and SSM parameters), so one shared set
 * of Lambdas can find and drive every environment in the account.
 */

import {
  AllocateAddressCommand,
  AuthorizeSecurityGroupIngressCommand,
  CreateSecurityGroupCommand,
  DeleteSecurityGroupCommand,
  DescribeAddressesCommand,
  DescribeInstancesCommand,
  DescribeSecurityGroupsCommand,
  EC2Client,
  ReleaseAddressCommand,
  RevokeSecurityGroupIngressCommand,
} from '@aws-sdk/client-ec2';
import {
  CreateSecretCommand,
  DeleteSecretCommand,
  DescribeSecretCommand,
  GetSecretValueCommand,
  PutSecretValueCommand,
  SecretsManagerClient,
} from '@aws-sdk/client-secrets-manager';
import { randomBytes } from 'node:crypto';
import { errorName, findParameter, listParametersUnder, sleep } from './aws';

const ec2 = new EC2Client({});
const secretsManager = new SecretsManagerClient({});

/** Tag naming which environment a resource (instance, EIP, SG) belongs to. */
export const ENV_TAG_KEY = 'cloud-vm-llm:env';

// A plain name: starts alphanumeric, then alphanumerics, dot, underscore or
// dash. Safe in an SSM parameter path, a Secrets Manager name, and a tag.
const ENV_NAME = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;

export function isValidEnvironmentName(name: string): boolean {
  return ENV_NAME.test(name);
}

/**
 * The environment a Function URL event addresses: the `env` query parameter,
 * else a JSON body's `environment` field (already parsed by the caller).
 * Mandatory — there is deliberately no default here: a control API that
 * silently assumed an environment could create or drive the wrong instance.
 * Conveniences like a default environment belong in the CLI, not in AWS.
 * Throws on a missing or invalid name.
 */
export function environmentFrom(
  query: Record<string, string | undefined> | undefined | null,
  bodyEnvironment?: unknown,
): string {
  const name = query?.env ?? (typeof bodyEnvironment === 'string' ? bodyEnvironment : '');
  if (!name) {
    throw new Error('missing node: pass ?env=<name> (or "environment" in the body)');
  }
  if (!isValidEnvironmentName(name)) {
    throw new Error(`invalid node name ${JSON.stringify(name)}`);
  }
  return name;
}

/** SSM parameter holding what an environment serves. */
export function deployConfigParam(env: string): string {
  return `/cloud-vm-llm/${env}/deploy-config`;
}

/** Secrets Manager name of an environment's API key. */
export function apiKeySecretName(env: string): string {
  return `cloud-vm-llm/${env}/api-key`;
}

/** Secrets Manager name of an environment's daemon token. */
export function daemonTokenSecretName(env: string): string {
  return `cloud-vm-llm/${env}/daemon-token`;
}

/** An environment's base URL, from its Elastic IP. */
export function baseUrlFor(publicIp: string, port: number | string): string {
  return `http://${publicIp}:${port}/v1`;
}

export interface EnvEip {
  allocationId: string;
  publicIp: string;
}

/** Find an environment's Elastic IP by tag, if it has been allocated. */
export async function findEnvEip(env: string): Promise<EnvEip | null> {
  const result = await ec2.send(
    new DescribeAddressesCommand({
      Filters: [{ Name: `tag:${ENV_TAG_KEY}`, Values: [env] }],
    }),
  );
  const address = result.Addresses?.[0];
  if (!address?.AllocationId || !address.PublicIp) {
    return null;
  }
  return { allocationId: address.AllocationId, publicIp: address.PublicIp };
}

/** Allocate the environment's Elastic IP if it does not exist yet. */
export async function ensureEnvEip(env: string): Promise<EnvEip> {
  const existing = await findEnvEip(env);
  if (existing) {
    return existing;
  }
  const created = await ec2.send(
    new AllocateAddressCommand({
      Domain: 'vpc',
      TagSpecifications: [
        {
          ResourceType: 'elastic-ip',
          Tags: [
            { Key: ENV_TAG_KEY, Value: env },
            { Key: 'Name', Value: `cloud-vm-llm-${env}` },
          ],
        },
      ],
    }),
  );
  if (!created.AllocationId || !created.PublicIp) {
    throw new Error('AllocateAddress returned no allocation');
  }
  return { allocationId: created.AllocationId, publicIp: created.PublicIp };
}

/** Find an environment's security group by tag. */
export async function findEnvSecurityGroup(env: string): Promise<string | null> {
  const result = await ec2.send(
    new DescribeSecurityGroupsCommand({
      Filters: [{ Name: `tag:${ENV_TAG_KEY}`, Values: [env] }],
    }),
  );
  return result.SecurityGroups?.[0]?.GroupId ?? null;
}

/**
 * The SSM parameter the gateway stack writes with the gateway's security group
 * id. The deploy Lambda reads it — best-effort — so an environment's ingress
 * admits the gateway alongside the deploying machine, whatever the deploying
 * machine's address. A parameter that cannot be read is reported as absent:
 * the deploy must not fail over an unreadable gateway record.
 */
export const GATEWAY_SG_PARAM = '/cloud-vm-llm/gateway/security-group-id';

/** The gateway's security group id, or null when no gateway is deployed. */
export async function findGatewaySecurityGroupId(): Promise<string | null> {
  try {
    const value = await findParameter(GATEWAY_SG_PARAM);
    return value && value.trim() ? value.trim() : null;
  } catch {
    return null;
  }
}

/**
 * The SSM parameter the control-plane stack writes with the control plane's
 * security group id. The deploy Lambda reads it — best-effort — so an
 * environment's ingress admits the control plane alongside the deploying
 * machine and the gateway, whatever the control plane's address. A parameter
 * that cannot be read is reported as absent: the deploy must not fail over an
 * unreadable control-plane record.
 */
export const CONTROL_PLANE_SG_PARAM = '/cloud-vm-llm/control-plane/security-group-id';

/** The control plane's security group id, or null when no control plane is deployed. */
export async function findControlPlaneSecurityGroupId(): Promise<string | null> {
  try {
    const value = await findParameter(CONTROL_PLANE_SG_PARAM);
    return value && value.trim() ? value.trim() : null;
  } catch {
    return null;
  }
}

/** The daemon's control API port — the port the control plane reaches the daemon on. */
export const DAEMON_API_PORT = 4242;

interface IngressRule {
  IpProtocol: 'tcp';
  FromPort: number;
  ToPort: number;
  IpRanges?: Array<{ CidrIp: string; Description?: string }>;
  UserIdGroupPairs?: Array<{ GroupId: string }>;
}

/**
 * The ingress the environment's instance SHALL admit:
 *
 * - the serving (engine) port: the deploying machine's own CIDR — the
 *   environment's own scoped ingress — plus the gateway's and the control
 *   plane's security groups, so a Lambda-hosted gateway and the control plane
 *   can reach the instance without any rule depending on the deploying
 *   machine's address; and
 * - the control API's port: the control plane's security group alone — the
 *   daemon is a control-plane concern, not a client-facing one.
 *
 * Both sources ride in one rule on the engine port: AWS merges same-port
 * rules into a single entry anyway, and one rule keeps the reconcile's
 * identity comparison exact.
 */
function desiredIngress(
  port: number,
  allowedCidrs: string[],
  gatewaySgId: string | null,
  controlPlaneSgId: string | null,
): IngressRule[] {
  const engineRule: IngressRule = {
    IpProtocol: 'tcp',
    FromPort: port,
    ToPort: port,
  };
  if (allowedCidrs.length > 0) {
    engineRule.IpRanges = allowedCidrs.map((cidr) => ({ CidrIp: cidr, Description: 'OpenAI-compatible API' }));
  }
  const engineSgs = [gatewaySgId, controlPlaneSgId].filter((id): id is string => !!id);
  if (engineSgs.length > 0) {
    engineRule.UserIdGroupPairs = engineSgs.map((id) => ({ GroupId: id }));
  }
  const wanted: IngressRule[] = [];
  if (engineRule.IpRanges || engineRule.UserIdGroupPairs) {
    wanted.push(engineRule);
  }
  if (controlPlaneSgId) {
    wanted.push({
      IpProtocol: 'tcp',
      FromPort: DAEMON_API_PORT,
      ToPort: DAEMON_API_PORT,
      UserIdGroupPairs: [{ GroupId: controlPlaneSgId }],
    });
  }
  return wanted;
}

/** A rule's identity, so two lists of rules compare without port-ordering. */
function ingressIdentity(rule: { FromPort?: number; IpRanges?: Array<{ CidrIp?: string }>; UserIdGroupPairs?: Array<{ GroupId?: string }> }): string {
  const cidr = (rule.IpRanges ?? []).map((r) => r.CidrIp).filter(Boolean).sort().join(',');
  const sgs = (rule.UserIdGroupPairs ?? []).map((p) => p.GroupId).filter(Boolean).sort().join(',');
  if (cidr && sgs) {
    return `cidr+sg:${rule.FromPort}:${cidr}:${sgs}`;
  }
  if (cidr) {
    return `cidr:${rule.FromPort}:${cidr}`;
  }
  if (sgs) {
    return `sg:${rule.FromPort}:${sgs}`;
  }
  return `other:${rule.FromPort}:${JSON.stringify(rule)}`;
}

/**
 * Thrown by ensureEnvSecurityGroup for a node with no security group yet, no
 * allowed CIDR and no gateway: the group would admit no client at all.
 */
export class MissingIngressError extends Error {
  constructor(env: string) {
    super(
      `node ${JSON.stringify(env)} has no security group yet and no gateway is deployed to reach it — provide allowedCidr`,
    );
    this.name = 'MissingIngressError';
  }
}

/** The CIDRs a group's current rules admit on the serving port, in order, without repeats. */
function currentCidrs(
  current: Array<{ FromPort?: number; ToPort?: number; IpRanges?: Array<{ CidrIp?: string }> }>,
  port: number,
): string[] {
  const cidrs: string[] = [];
  for (const rule of current) {
    if (rule.FromPort === undefined || rule.ToPort === undefined || rule.FromPort > port || port > rule.ToPort) {
      continue;
    }
    for (const range of rule.IpRanges ?? []) {
      if (range.CidrIp && !cidrs.includes(range.CidrIp)) {
        cidrs.push(range.CidrIp);
      }
    }
  }
  return cidrs;
}

/** Whether the current ingress is exactly the wanted one. */
function ingressMatches(current: Array<{ FromPort?: number; IpRanges?: Array<{ CidrIp?: string }>; UserIdGroupPairs?: Array<{ GroupId?: string }> }>, wanted: IngressRule[]): boolean {
  const currentIds = current.map(ingressIdentity).sort();
  const wantedIds = wanted.map(ingressIdentity).sort();
  return currentIds.length === wantedIds.length && currentIds.every((id, i) => id === wantedIds[i]);
}

/**
 * Ensure the environment's security group exists in the shared VPC and admits
 * exactly the wanted ingress — the allowed CIDR, the gateway's security group
 * and the control plane's security group on the serving port, and the control
 * plane's security group alone on the control API's port. Ingress is per
 * environment — each environment scopes who can reach its own instance — so on
 * a CIDR or source change the old rules are revoked before the new ones are
 * authorised.
 *
 * An empty `allowedCidr` keeps the CIDRs the group already admits on the
 * serving port, while the gateway and control-plane rules are still brought up
 * to date — so a redeploy with no CIDR re-admits a control plane or gateway
 * whose security group has changed. A group that does not exist yet may be
 * created with no CIDR only when a gateway is deployed to reach it; otherwise
 * it throws MissingIngressError.
 */
export async function ensureEnvSecurityGroup(
  env: string,
  vpcId: string,
  port: number,
  allowedCidr: string,
  gatewaySgId?: string | null,
  controlPlaneSgId?: string | null,
): Promise<string> {
  let groupId = await findEnvSecurityGroup(env);
  if (!groupId && !allowedCidr && !gatewaySgId) {
    throw new MissingIngressError(env);
  }
  if (!groupId) {
    const created = await ec2.send(
      new CreateSecurityGroupCommand({
        GroupName: `cloud-vm-llm-${env}`,
        Description: `cloud-vm-llm environment ${env} - ingress restricted to its allowed CIDR, the gateway and the control plane`,
        VpcId: vpcId,
        TagSpecifications: [
          {
            ResourceType: 'security-group',
            Tags: [
              { Key: ENV_TAG_KEY, Value: env },
              { Key: 'Name', Value: `cloud-vm-llm-${env}` },
            ],
          },
        ],
      }),
    );
    if (!created.GroupId) {
      throw new Error('CreateSecurityGroup returned no group id');
    }
    groupId = created.GroupId;
  }

  // Reconcile ingress to exactly the wanted rules.
  const described = await ec2.send(
    new DescribeSecurityGroupsCommand({ GroupIds: [groupId] }),
  );
  const current = described.SecurityGroups?.[0]?.IpPermissions ?? [];
  const cidrs = allowedCidr ? [allowedCidr] : currentCidrs(current, port);
  const wanted = desiredIngress(port, cidrs, gatewaySgId ?? null, controlPlaneSgId ?? null);
  if (ingressMatches(current, wanted)) {
    return groupId;
  }
  if (current.length > 0) {
    await ec2.send(
      new RevokeSecurityGroupIngressCommand({ GroupId: groupId, IpPermissions: current }),
    );
  }
  for (const rule of wanted) {
    await ec2.send(
      new AuthorizeSecurityGroupIngressCommand({
        GroupId: groupId,
        IpPermissions: [rule],
      }),
    );
  }
  return groupId;
}

/**
 * What ensureEnvApiKey did to the environment's API-key secret. The caller
 * reports it — the action, never the value: a rotated key invalidates the one
 * a live agent may still be holding, and that must be visible.
 */
export type EnvApiKeyAction = 'created' | 'rotated' | 'unchanged';

/**
 * Ensure the environment's API-key secret exists, generating a value on first
 * creation. The key is per environment, so revoking or rotating one endpoint
 * never touches another.
 *
 * A supplied key is stored: the secret is created with it when absent, and
 * set to it (PutSecretValue) when present — a deliberate rotation, invalidating
 * the previous key. Without one the secret is generated on first creation and
 * otherwise left alone: a redeploy must never mint a new key out from under a
 * live agent, and rotation is only ever explicit.
 */
export async function ensureEnvApiKey(env: string, providedKey?: string): Promise<EnvApiKeyAction> {
  const name = apiKeySecretName(env);
  let exists = false;
  try {
    await secretsManager.send(new DescribeSecretCommand({ SecretId: name }));
    exists = true;
  } catch (err) {
    if (errorName(err) !== 'ResourceNotFoundException') {
      throw err;
    }
  }
  if (providedKey) {
    if (exists) {
      await secretsManager.send(new PutSecretValueCommand({ SecretId: name, SecretString: providedKey }));
      return 'rotated';
    }
    await secretsManager.send(
      new CreateSecretCommand({
        Name: name,
        Description: `API key for the cloud-vm-llm environment ${env}`,
        SecretString: providedKey,
      }),
    );
    return 'created';
  }
  if (exists) {
    return 'unchanged';
  }
  await secretsManager.send(
    new CreateSecretCommand({
      Name: name,
      Description: `API key for the cloud-vm-llm environment ${env}`,
      SecretString: randomBytes(36).toString('base64url'),
    }),
  );
  return 'created';
}

/**
 * Ensure the environment's daemon-token secret exists, generating a value on
 * first creation. The token is per environment — the daemon on the instance
 * authenticates every control-API request with it — so it is generated once
 * and never regenerated by a redeploy: a new value would invalidate a running
 * instance's daemon and its boot. Rotation is only ever explicit, the same
 * terms as the API key.
 */
export async function ensureEnvDaemonToken(env: string): Promise<'created' | 'unchanged'> {
  const name = daemonTokenSecretName(env);
  let exists = false;
  try {
    await secretsManager.send(new DescribeSecretCommand({ SecretId: name }));
    exists = true;
  } catch (err) {
    if (errorName(err) !== 'ResourceNotFoundException') {
      throw err;
    }
  }
  if (exists) {
    return 'unchanged';
  }
  await secretsManager.send(
    new CreateSecretCommand({
      Name: name,
      Description: `Daemon token for the cloud-vm-llm environment ${env}`,
      SecretString: randomBytes(36).toString('base64url'),
    }),
  );
  return 'created';
}

/** Read an environment's daemon token. */
export async function readEnvDaemonToken(env: string): Promise<string> {
  const result = await secretsManager.send(
    new GetSecretValueCommand({ SecretId: daemonTokenSecretName(env) }),
  );
  return result.SecretString ?? '';
}

/**
 * Delete an environment's daemon-token secret, immediately and past recovery —
 * the node itself is going (or has gone). Returns whether the secret was
 * there; with dryRun it only reports what it finds.
 */
export async function deleteEnvDaemonToken(env: string, dryRun = false): Promise<boolean> {
  const name = daemonTokenSecretName(env);
  try {
    await secretsManager.send(new DescribeSecretCommand({ SecretId: name }));
  } catch (err) {
    if (errorName(err) === 'ResourceNotFoundException') {
      return false;
    }
    throw err;
  }
  if (!dryRun) {
    await secretsManager.send(new DeleteSecretCommand({ SecretId: name, ForceDeleteWithoutRecovery: true }));
  }
  return true;
}

/** Read an environment's API key. */
export async function readEnvApiKey(env: string): Promise<string> {
  const result = await secretsManager.send(
    new GetSecretValueCommand({ SecretId: apiKeySecretName(env) }),
  );
  return result.SecretString ?? '';
}

/**
 * Every stored deploy-config under the plane's SSM path, keyed by node
 * name. This is how the plane knows what it has deployed when it is asked for
 * an inventory without being named a node.
 */
export async function listEnvDeployConfigs(): Promise<Map<string, string>> {
  const configs = new Map<string, string>();
  for (const { name, value } of await listParametersUnder('/cloud-vm-llm/')) {
    const match = /^\/cloud-vm-llm\/([^/]+)\/deploy-config$/.exec(name);
    if (match) {
      configs.set(match[1], value);
    }
  }
  return configs;
}

/**
 * Every node named by the env tag on a resource — Elastic IPs, security
 * groups and instances alike. A resource tagged for a node belongs to
 * one whether or not its deploy ever wrote state, so the tag values complete
 * the picture the deploy-config parameters start.
 */
export async function taggedEnvNames(): Promise<string[]> {
  // A `*` value on a tag filter matches any value: everything that carries
  // the env tag, which is exactly what this plane names.
  const filters = [{ Name: `tag:${ENV_TAG_KEY}`, Values: ['*'] }];
  const names = new Set<string>();
  const envOf = (tags?: { Key?: string; Value?: string }[]): string | undefined =>
    tags?.find((t) => t.Key === ENV_TAG_KEY)?.Value;
  const addresses = await ec2.send(new DescribeAddressesCommand({ Filters: filters }));
  for (const address of addresses.Addresses ?? []) {
    const env = envOf(address.Tags);
    if (env) names.add(env);
  }
  const groups = await ec2.send(new DescribeSecurityGroupsCommand({ Filters: filters }));
  for (const group of groups.SecurityGroups ?? []) {
    const env = envOf(group.Tags);
    if (env) names.add(env);
  }
  const instances = await ec2.send(new DescribeInstancesCommand({ Filters: filters }));
  for (const instance of instances.Reservations?.flatMap((r) => r.Instances ?? []) ?? []) {
    const env = envOf(instance.Tags);
    if (env) names.add(env);
  }
  return [...names];
}

/** Release an Elastic IP by allocation id. */
export async function releaseEip(allocationId: string): Promise<void> {
  await ec2.send(new ReleaseAddressCommand({ AllocationId: allocationId }));
}

/**
 * How often to retry a security-group delete before giving up: an instance
 * that was just terminated can hold its group for a few seconds on the way out.
 */
const SG_DELETE_ATTEMPTS = 6;

/**
 * Delete a security group by id, tolerating the brief window in which just-
 * terminated instances still depend on it. Any other error — or a dependency
 * that outlasts the retries — throws: an undeploy that left a group behind
 * must say so rather than report a clean teardown.
 */
export async function deleteSecurityGroup(groupId: string, retryDelayMs = 2000): Promise<void> {
  for (let attempt = 1; ; attempt++) {
    try {
      await ec2.send(new DeleteSecurityGroupCommand({ GroupId: groupId }));
      return;
    } catch (err) {
      if (errorName(err) !== 'DependencyViolation' || attempt >= SG_DELETE_ATTEMPTS) {
        throw err;
      }
      await sleep(retryDelayMs);
    }
  }
}

/**
 * Delete the node's API-key secret, immediately and past recovery —
 * the node itself is going (or has gone). Returns whether the secret
 * was there; with dryRun it only reports what it finds.
 */
export async function deleteEnvApiKey(env: string, dryRun = false): Promise<boolean> {
  const name = apiKeySecretName(env);
  try {
    await secretsManager.send(new DescribeSecretCommand({ SecretId: name }));
  } catch (err) {
    if (errorName(err) === 'ResourceNotFoundException') {
      return false;
    }
    throw err;
  }
  if (!dryRun) {
    await secretsManager.send(new DeleteSecretCommand({ SecretId: name, ForceDeleteWithoutRecovery: true }));
  }
  return true;
}

