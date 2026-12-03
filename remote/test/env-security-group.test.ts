import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  AuthorizeSecurityGroupIngressCommand,
  CreateSecurityGroupCommand,
  RevokeSecurityGroupIngressCommand,
} from '@aws-sdk/client-ec2';

// The EC2 client is a fake: current ingress rules per test, everything the
// Lambda sends is recorded.
let currentRules: unknown[] = [];
let existingSg: string | null = 'sg-1';
let gatewaySgParam: string | null = 'sg-gateway';
let controlPlaneSgParam: string | null = null;
const sent: unknown[] = [];

vi.mock('@aws-sdk/client-ec2', () => {
  class DescribeSecurityGroupsCommand {
    constructor(public input: unknown) {}
  }
  class RevokeSecurityGroupIngressCommand {
    constructor(public input: unknown) {}
  }
  class AuthorizeSecurityGroupIngressCommand {
    constructor(public input: unknown) {}
  }
  class CreateSecurityGroupCommand {
    constructor(public input: unknown) {}
  }
  class AllocateAddressCommand {
    constructor(public input: unknown) {}
  }
  class DescribeAddressesCommand {
    constructor(public input: unknown) {}
  }
  class ReleaseAddressCommand {
    constructor(public input: unknown) {}
  }
  const send = async (cmd: unknown) => {
    sent.push(cmd);
    if (cmd instanceof DescribeSecurityGroupsCommand) {
      const input = (cmd as { input: { Filters?: unknown[]; GroupIds?: string[] } }).input;
      if (input?.Filters) {
        // The tag-filtered lookup: the environment's own SG, when it exists.
        return { SecurityGroups: existingSg ? [{ GroupId: existingSg }] : [] };
      }
      // The reconciliation read: the rules currently on the group.
      return { SecurityGroups: [{ GroupId: existingSg, IpPermissions: currentRules }] };
    }
    if (cmd instanceof CreateSecurityGroupCommand) {
      return { GroupId: 'sg-new' };
    }
    return {};
  };
  return {
    EC2Client: vi.fn().mockImplementation(() => ({ send })),
    DescribeSecurityGroupsCommand,
    RevokeSecurityGroupIngressCommand,
    AuthorizeSecurityGroupIngressCommand,
    CreateSecurityGroupCommand,
    AllocateAddressCommand,
    DescribeAddressesCommand,
    ReleaseAddressCommand,
  };
});

vi.mock('../lambda/shared/aws', () => ({
  errorName: (err: unknown) => (err instanceof Error ? err.name : String(err)),
  findParameter: async (name: string) =>
    name === '/cloud-vm-llm/control-plane/security-group-id' ? controlPlaneSgParam : gatewaySgParam,
  listParametersUnder: async () => [],
  sleep: async () => undefined,
}));

import {
  CONTROL_PLANE_SG_PARAM,
  DAEMON_API_PORT,
  ensureEnvSecurityGroup,
  findControlPlaneSecurityGroupId,
  findGatewaySecurityGroupId,
  GATEWAY_SG_PARAM,
  MissingIngressError,
} from '../lambda/shared/environments';

const CIDR_RULE = {
  IpProtocol: 'tcp',
  FromPort: 8000,
  ToPort: 8000,
  IpRanges: [{ CidrIp: '203.0.113.7/32', Description: 'OpenAI-compatible API' }],
};
// Both sources ride in one rule: AWS merges same-port rules into a single
// entry anyway, and one rule keeps the identity comparison exact.
const COMBINED_RULE = {
  ...CIDR_RULE,
  UserIdGroupPairs: [{ GroupId: 'sg-gateway' }],
};
// With the control plane admitted too, both security groups ride the one
// engine-port rule.
const THREE_SOURCE_RULE = {
  ...CIDR_RULE,
  UserIdGroupPairs: [{ GroupId: 'sg-gateway' }, { GroupId: 'sg-control-plane' }],
};
// The control plane's daemon port: the control plane alone, never the CIDR.
const CONTROL_API_RULE = {
  IpProtocol: 'tcp',
  FromPort: DAEMON_API_PORT,
  ToPort: DAEMON_API_PORT,
  UserIdGroupPairs: [{ GroupId: 'sg-control-plane' }],
};

beforeEach(() => {
  sent.length = 0;
  currentRules = [];
  existingSg = 'sg-1';
  gatewaySgParam = 'sg-gateway';
  controlPlaneSgParam = null;
});

describe('ensureEnvSecurityGroup', () => {

  it('creates the environment security group when absent', async () => {
    existingSg = null;
    const groupId = await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '203.0.113.7/32', 'sg-gateway');
    expect(groupId).toBe('sg-new');
    const create = sent.find((c) => c instanceof CreateSecurityGroupCommand) as CreateSecurityGroupCommand;
    expect(create.input).toMatchObject({ GroupName: 'cloud-vm-llm-glimmer', VpcId: 'vpc-1' });
    // The group is created empty, then reconciled to the one rule carrying both sources.
    const authorize = sent.filter((c) => c instanceof AuthorizeSecurityGroupIngressCommand) as AuthorizeSecurityGroupIngressCommand[];
    expect(authorize).toHaveLength(1);
  });

  it('reconciles a CIDR-only ingress to add the gateway security group', async () => {
    currentRules = [{ ...CIDR_RULE }];
    const groupId = await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '203.0.113.7/32', 'sg-gateway');
    expect(groupId).toBe('sg-1');

    const revoke = sent.find((c) => c instanceof RevokeSecurityGroupIngressCommand) as RevokeSecurityGroupIngressCommand;
    expect(revoke).toBeDefined();
    const authorize = sent.filter((c) => c instanceof AuthorizeSecurityGroupIngressCommand) as AuthorizeSecurityGroupIngressCommand[];
    expect(authorize).toHaveLength(1);
    const source = (authorize[0].input as { IpPermissions: Array<Record<string, unknown>> }).IpPermissions[0];
    expect(source).toEqual(COMBINED_RULE);
  });

  it('is a no-op when the ingress already admits both the CIDR and the gateway', async () => {
    currentRules = [{ ...COMBINED_RULE }];
    const groupId = await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '203.0.113.7/32', 'sg-gateway');
    expect(groupId).toBe('sg-1');
    expect(sent.some((c) => c instanceof RevokeSecurityGroupIngressCommand)).toBe(false);
    expect(sent.some((c) => c instanceof AuthorizeSecurityGroupIngressCommand)).toBe(false);
  });

  it('admits only the CIDR when no gateway is deployed', async () => {
    currentRules = [{ ...CIDR_RULE }];
    const groupId = await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '203.0.113.7/32', null);
    expect(groupId).toBe('sg-1');
    expect(sent.some((c) => c instanceof RevokeSecurityGroupIngressCommand)).toBe(false);
    expect(sent.some((c) => c instanceof AuthorizeSecurityGroupIngressCommand)).toBe(false);
  });

  it('replaces a stale CIDR with the stated one, keeping the gateway rule', async () => {
    currentRules = [{ ...COMBINED_RULE, IpRanges: [{ CidrIp: '198.51.100.9/32' }] }];
    await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '203.0.113.7/32', 'sg-gateway');
    const revoke = sent.find((c) => c instanceof RevokeSecurityGroupIngressCommand) as RevokeSecurityGroupIngressCommand;
    expect(revoke).toBeDefined();
    const authorize = sent.filter((c) => c instanceof AuthorizeSecurityGroupIngressCommand) as AuthorizeSecurityGroupIngressCommand[];
    expect(authorize).toHaveLength(1);
    const source = (authorize[0].input as { IpPermissions: Array<Record<string, unknown>> }).IpPermissions[0];
    expect(source).toEqual(COMBINED_RULE);
  });

  it('drops the gateway rule when the gateway is no longer deployed', async () => {
    currentRules = [{ ...COMBINED_RULE }];
    await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '203.0.113.7/32', null);
    const authorize = sent.filter((c) => c instanceof AuthorizeSecurityGroupIngressCommand) as AuthorizeSecurityGroupIngressCommand[];
    expect(authorize).toHaveLength(1);
    const source = (authorize[0].input as { IpPermissions: Array<Record<string, unknown>> }).IpPermissions[0];
    expect(source).toEqual(CIDR_RULE);
  });
});

describe('ensureEnvSecurityGroup — the control plane', () => {
  it('admits the control plane on the engine port and the control API port', async () => {
    const groupId = await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '203.0.113.7/32', 'sg-gateway', 'sg-control-plane');
    expect(groupId).toBe('sg-1');
    const authorize = sent.filter((c) => c instanceof AuthorizeSecurityGroupIngressCommand) as AuthorizeSecurityGroupIngressCommand[];
    const rules = authorize.flatMap((c) => (c.input as { IpPermissions: Array<Record<string, unknown>> }).IpPermissions);
    expect(rules).toHaveLength(2);
    expect(rules[0]).toEqual(THREE_SOURCE_RULE);
    expect(rules[1]).toEqual(CONTROL_API_RULE);
  });

  it('admits the control plane on the engine port alone when the gateway is not deployed', async () => {
    const groupId = await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '203.0.113.7/32', null, 'sg-control-plane');
    expect(groupId).toBe('sg-1');
    const authorize = sent.filter((c) => c instanceof AuthorizeSecurityGroupIngressCommand) as AuthorizeSecurityGroupIngressCommand[];
    const rules = authorize.flatMap((c) => (c.input as { IpPermissions: Array<Record<string, unknown>> }).IpPermissions);
    expect(rules).toHaveLength(2);
    expect(rules[0]).toEqual({
      ...CIDR_RULE,
      UserIdGroupPairs: [{ GroupId: 'sg-control-plane' }],
    });
    expect(rules[1]).toEqual(CONTROL_API_RULE);
  });

  it('is a no-op when the ingress already admits the control plane on both ports', async () => {
    currentRules = [{ ...THREE_SOURCE_RULE }, { ...CONTROL_API_RULE }];
    const groupId = await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '203.0.113.7/32', 'sg-gateway', 'sg-control-plane');
    expect(groupId).toBe('sg-1');
    expect(sent.some((c) => c instanceof RevokeSecurityGroupIngressCommand)).toBe(false);
    expect(sent.some((c) => c instanceof AuthorizeSecurityGroupIngressCommand)).toBe(false);
  });

  it('drops the control-plane rules when no control plane is deployed', async () => {
    currentRules = [{ ...THREE_SOURCE_RULE }, { ...CONTROL_API_RULE }];
    await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '203.0.113.7/32', 'sg-gateway', null);
    const authorize = sent.filter((c) => c instanceof AuthorizeSecurityGroupIngressCommand) as AuthorizeSecurityGroupIngressCommand[];
    const rules = authorize.flatMap((c) => (c.input as { IpPermissions: Array<Record<string, unknown>> }).IpPermissions);
    expect(rules).toHaveLength(1);
    expect(rules[0]).toEqual(COMBINED_RULE);
  });
});

describe('ensureEnvSecurityGroup — no allowed CIDR', () => {
  const authorised = () =>
    (sent.filter((c) => c instanceof AuthorizeSecurityGroupIngressCommand) as AuthorizeSecurityGroupIngressCommand[]).flatMap(
      (c) => (c.input as { IpPermissions: Array<Record<string, unknown>> }).IpPermissions,
    );

  it('keeps the CIDR an existing group admits and re-admits a replaced control plane', async () => {
    // The group still admits the control plane's old security group: the
    // control-plane stack was torn down and created again.
    currentRules = [
      { ...CIDR_RULE, UserIdGroupPairs: [{ GroupId: 'sg-gateway' }, { GroupId: 'sg-old-plane' }] },
      { ...CONTROL_API_RULE, UserIdGroupPairs: [{ GroupId: 'sg-old-plane' }] },
    ];
    await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '', 'sg-gateway', 'sg-control-plane');
    expect(sent.some((c) => c instanceof RevokeSecurityGroupIngressCommand)).toBe(true);
    expect(authorised()).toEqual([THREE_SOURCE_RULE, CONTROL_API_RULE]);
  });

  it('is a no-op when an existing group is already up to date', async () => {
    currentRules = [{ ...THREE_SOURCE_RULE }, { ...CONTROL_API_RULE }];
    await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '', 'sg-gateway', 'sg-control-plane');
    expect(sent.some((c) => c instanceof RevokeSecurityGroupIngressCommand)).toBe(false);
    expect(sent.some((c) => c instanceof AuthorizeSecurityGroupIngressCommand)).toBe(false);
  });

  it('creates a new group admitting only the gateway and the control plane when a gateway is deployed', async () => {
    existingSg = null;
    const groupId = await ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '', 'sg-gateway', 'sg-control-plane');
    expect(groupId).toBe('sg-new');
    expect(authorised()).toEqual([
      { IpProtocol: 'tcp', FromPort: 8000, ToPort: 8000, UserIdGroupPairs: [{ GroupId: 'sg-gateway' }, { GroupId: 'sg-control-plane' }] },
      CONTROL_API_RULE,
    ]);
  });

  it('refuses a new group when no gateway is deployed, creating nothing', async () => {
    existingSg = null;
    await expect(ensureEnvSecurityGroup('glimmer', 'vpc-1', 8000, '', null, 'sg-control-plane')).rejects.toBeInstanceOf(
      MissingIngressError,
    );
    expect(sent.some((c) => c instanceof CreateSecurityGroupCommand)).toBe(false);
  });
});

describe('findGatewaySecurityGroupId', () => {
  beforeEach(() => {
    sent.length = 0;
    gatewaySgParam = 'sg-gateway';
  });

  it('reads the gateway security group id from the well-known parameter', async () => {
    const id = await findGatewaySecurityGroupId();
    expect(id).toBe('sg-gateway');
  });

  it('reports null when the gateway is not deployed', async () => {
    gatewaySgParam = null;
    expect(await findGatewaySecurityGroupId()).toBeNull();
  });

  it('reports null when the parameter is empty', async () => {
    gatewaySgParam = '   ';
    expect(await findGatewaySecurityGroupId()).toBeNull();
  });

  it('reads the parameter the gateway stack writes', () => {
    expect(GATEWAY_SG_PARAM).toBe('/cloud-vm-llm/gateway/security-group-id');
  });
});

describe('findControlPlaneSecurityGroupId', () => {
  beforeEach(() => {
    controlPlaneSgParam = 'sg-control-plane';
  });

  it('reads the control plane security group id from the well-known parameter', async () => {
    const id = await findControlPlaneSecurityGroupId();
    expect(id).toBe('sg-control-plane');
  });

  it('reports null when the control plane is not deployed', async () => {
    controlPlaneSgParam = null;
    expect(await findControlPlaneSecurityGroupId()).toBeNull();
  });

  it('reports null when the parameter is empty', async () => {
    controlPlaneSgParam = '   ';
    expect(await findControlPlaneSecurityGroupId()).toBeNull();
  });

  it('reads the parameter the control plane stack writes', () => {
    expect(CONTROL_PLANE_SG_PARAM).toBe('/cloud-vm-llm/control-plane/security-group-id');
  });
});
