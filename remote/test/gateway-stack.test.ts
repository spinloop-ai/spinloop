import * as cdk from 'aws-cdk-lib';
import { Match, Template } from 'aws-cdk-lib/assertions';
import * as fs from 'fs';
import * as os from 'os';
import * as path from 'path';
import { describe, expect, it, vi } from 'vitest';
import { GatewayStack } from '../lib/gateway-stack';
import { loadConfig, loadGatewayConfig } from '../lib/config';

// Keep tests hermetic: never read the developer's real .env.
const NO_DOTENV = path.join(os.tmpdir(), 'cloud-vm-llm-no-such-env');

function tempAsset(): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'cloud-vm-llm-gateway-asset-'));
  fs.writeFileSync(path.join(dir, 'bootstrap'), '#!/bin/sh\n');
  fs.mkdirSync(path.join(dir, 'config'));
  fs.writeFileSync(
    path.join(dir, 'config', 'fleet.yaml'),
    'nodes:\n  - name: n\n    host: 127.0.0.1\n    port: 1\n',
  );
  return dir;
}

function gatewayTemplate(
  context: Record<string, unknown> = {},
  overrides: { assetPath?: string; callerToken?: string; vpcId?: string; privateSubnetIds?: string; privateSubnetAZs?: string; startUrl?: string; stopUrl?: string; statsUrl?: string; envUrl?: string } = {},
): Template {
  const app = new cdk.App({ context });
  const config = loadConfig(app, NO_DOTENV);
  return Template.fromStack(
    new GatewayStack(app, 'test-gateway', {
      config,
      env: { region: config.region },
      assetPath: overrides.assetPath ?? tempAsset(),
      callerToken: overrides.callerToken ?? 'test-caller-token',
      vpcId: overrides.vpcId ?? 'vpc-test',
      privateSubnetIds: overrides.privateSubnetIds ?? 'subnet-a,subnet-b',
      privateSubnetAZs: overrides.privateSubnetAZs ?? 'us-east-1b,us-east-1c',
      startUrl: overrides.startUrl ?? 'https://start.lambda-url.us-east-1.on.aws/',
      stopUrl: overrides.stopUrl ?? 'https://stop.lambda-url.us-east-1.on.aws/',
      statsUrl: overrides.statsUrl ?? 'https://stats.lambda-url.us-east-1.on.aws/',
      envUrl: overrides.envUrl ?? 'https://env.lambda-url.us-east-1.on.aws/',
    }),
  );
}

describe('gateway config', () => {
  it('falls back to OPENAI_API_KEY when the gateway token is empty', () => {
    vi.stubEnv('SPINLOOP_GATEWAY_API_TOKEN', '');
    vi.stubEnv('OPENAI_API_KEY', 'fallback-token');
    try {
      const config = loadGatewayConfig(new cdk.App());
      expect(config.callerToken).toBe('fallback-token');
    } finally {
      vi.unstubAllEnvs();
    }
  });
});

describe('gateway stack', () => {
  it('hosts the gateway as a custom-runtime Lambda behind a Function URL', () => {
    const template = gatewayTemplate();

    template.hasResourceProperties('AWS::Lambda::Function', {
      Runtime: 'provided.al2',
      Architectures: ['arm64'],
      Timeout: 900,
      MemorySize: 512,
      Handler: 'bootstrap',
      Environment: {
        Variables: {
          SPINLOOP_LAMBDA: '1',
          SPINLOOP_GATEWAY_API_TOKEN: 'test-caller-token',
          SPINLOOP_CLOUD_START_URL: 'https://start.lambda-url.us-east-1.on.aws/',
          SPINLOOP_CLOUD_STOP_URL: 'https://stop.lambda-url.us-east-1.on.aws/',
          SPINLOOP_CLOUD_STATS_URL: 'https://stats.lambda-url.us-east-1.on.aws/',
          SPINLOOP_CLOUD_ENV_URL: 'https://env.lambda-url.us-east-1.on.aws/',
        },
      },
    });

    template.hasResourceProperties('AWS::Lambda::Url', {
      AuthType: 'NONE',
      InvokeMode: 'RESPONSE_STREAM',
    });
  });

  it('runs the gateway in the control plane VPC and admits it by security group', () => {
    const template = gatewayTemplate();

    // The function is attached to the control plane's private subnets, with
    // the gateway's own security group (no ingress, outbound all).
    template.hasResourceProperties('AWS::Lambda::Function', {
      VpcConfig: {
        SubnetIds: Match.arrayWith(['subnet-a', 'subnet-b']),
        SecurityGroupIds: Match.arrayWith([Match.objectLike({})]),
      },
    });

    // The gateway's security group is created in the same VPC, outbound only.
    template.hasResourceProperties('AWS::EC2::SecurityGroup', {
      GroupDescription: Match.stringLikeRegexp('gateway'),
      VpcId: 'vpc-test',
      // Outbound only — no ingress rules at all.
      SecurityGroupEgress: Match.arrayWith([Match.objectLike({ IpProtocol: '-1' })]),
    });

    // The gateway stack records the gateway's security group id for the
    // control plane to admit on every environment's ingress.
    template.hasResourceProperties('AWS::SSM::Parameter', {
      Name: '/cloud-vm-llm/gateway/security-group-id',
    });
  });

  it('scopes the function role to the three control-plane calls it makes', () => {
    const template = gatewayTemplate();

    // Invoke the start, stats and env functions (via Function URL) for a wake,
    // a status read and a cloud node's engine key. The plane is stated outright in the function's environment,
    // so no CloudFormation permission is needed.
    template.hasResourceProperties('AWS::IAM::Policy', {
      PolicyDocument: {
        Statement: Match.arrayWith([
          Match.objectLike({
            Action: 'lambda:InvokeFunctionUrl',
            Resource: Match.arrayWith([
              { 'Fn::ImportValue': 'cloud-vm-llm:StartFnArn' },
              { 'Fn::ImportValue': 'cloud-vm-llm:StatsFnArn' },
              { 'Fn::ImportValue': 'cloud-vm-llm:EnvFnArn' },
            ]),
          }),
          Match.objectLike({
            Action: 'lambda:InvokeFunction',
            Resource: Match.arrayWith([
              { 'Fn::ImportValue': 'cloud-vm-llm:StartFnArn' },
              { 'Fn::ImportValue': 'cloud-vm-llm:StatsFnArn' },
              { 'Fn::ImportValue': 'cloud-vm-llm:EnvFnArn' },
            ]),
          }),
        ]),
      },
    });
    // Nothing else: the stated plane needs no other grant.
    template.resourceCountIs('AWS::IAM::Policy', 1);
  });

  it('emits the URL, the gateway security group and the region — never the caller token', () => {
    const template = gatewayTemplate();
    const outputs = Object.keys(template.findOutputs('*'));
    expect(outputs.sort()).toEqual(['GatewaySecurityGroupId', 'GatewayUrl', 'Region']);
  });

  it('refuses to synthesize without a function asset', () => {
    const app = new cdk.App({ context: { gatewayAsset: '' } });
    const config = loadConfig(app, NO_DOTENV);
    expect(
      () =>
        new GatewayStack(app, 'test-gateway', {
          config,
          env: { region: config.region },
          assetPath: '',
          callerToken: 'test-caller-token',
          vpcId: 'vpc-test',
          privateSubnetIds: 'subnet-a',
          privateSubnetAZs: 'us-east-1b',
          startUrl: 'https://start.lambda-url.us-east-1.on.aws/',
          stopUrl: 'https://stop.lambda-url.us-east-1.on.aws/',
          statsUrl: 'https://stats.lambda-url.us-east-1.on.aws/',
          envUrl: 'https://env.lambda-url.us-east-1.on.aws/',
        }),
    ).toThrow(/gatewayAsset/);
  });

  it('refuses to synthesize without a caller token', () => {
    const app = new cdk.App();
    const config = loadConfig(app, NO_DOTENV);
    expect(
      () =>
        new GatewayStack(app, 'test-gateway', {
          config,
          env: { region: config.region },
          assetPath: tempAsset(),
          callerToken: '',
          vpcId: 'vpc-test',
          privateSubnetIds: 'subnet-a',
          privateSubnetAZs: 'us-east-1b',
          startUrl: 'https://start.lambda-url.us-east-1.on.aws/',
          stopUrl: 'https://stop.lambda-url.us-east-1.on.aws/',
          statsUrl: 'https://stats.lambda-url.us-east-1.on.aws/',
          envUrl: 'https://env.lambda-url.us-east-1.on.aws/',
        }),
    ).toThrow(/SPINLOOP_GATEWAY_API_TOKEN/);
  });

  it('refuses to synthesize without the control plane VPC', () => {
    const app = new cdk.App();
    const config = loadConfig(app, NO_DOTENV);
    expect(
      () =>
        new GatewayStack(app, 'test-gateway', {
          config,
          env: { region: config.region },
          assetPath: tempAsset(),
          callerToken: 'test-caller-token',
          vpcId: '',
          privateSubnetIds: 'subnet-a',
          privateSubnetAZs: 'us-east-1b',
          startUrl: 'https://start.lambda-url.us-east-1.on.aws/',
          stopUrl: 'https://stop.lambda-url.us-east-1.on.aws/',
          statsUrl: 'https://stats.lambda-url.us-east-1.on.aws/',
          envUrl: 'https://env.lambda-url.us-east-1.on.aws/',
        }),
    ).toThrow(/gatewayVpcId/);
  });

  it('refuses to synthesize without the control plane subnets', () => {
    const app = new cdk.App();
    const config = loadConfig(app, NO_DOTENV);
    expect(
      () =>
        new GatewayStack(app, 'test-gateway', {
          config,
          env: { region: config.region },
          assetPath: tempAsset(),
          callerToken: 'test-caller-token',
          vpcId: 'vpc-test',
          privateSubnetIds: '',
          privateSubnetAZs: 'us-east-1b',
          startUrl: 'https://start.lambda-url.us-east-1.on.aws/',
          stopUrl: 'https://stop.lambda-url.us-east-1.on.aws/',
          statsUrl: 'https://stats.lambda-url.us-east-1.on.aws/',
          envUrl: 'https://env.lambda-url.us-east-1.on.aws/',
        }),
    ).toThrow(/gatewayPrivateSubnetIds/);
  });

  it('refuses to synthesize when the subnet list is empty of ids', () => {
    const app = new cdk.App();
    const config = loadConfig(app, NO_DOTENV);
    expect(
      () =>
        new GatewayStack(app, 'test-gateway', {
          config,
          env: { region: config.region },
          assetPath: tempAsset(),
          callerToken: 'test-caller-token',
          vpcId: 'vpc-test',
          privateSubnetIds: ' , ,',
          privateSubnetAZs: 'us-east-1b',
          startUrl: 'https://start.lambda-url.us-east-1.on.aws/',
          stopUrl: 'https://stop.lambda-url.us-east-1.on.aws/',
          statsUrl: 'https://stats.lambda-url.us-east-1.on.aws/',
          envUrl: 'https://env.lambda-url.us-east-1.on.aws/',
        }),
    ).toThrow(/at least one private subnet/);
  });

  it('refuses to synthesize without the subnet zones', () => {
    const app = new cdk.App();
    const config = loadConfig(app, NO_DOTENV);
    expect(
      () =>
        new GatewayStack(app, 'test-gateway', {
          config,
          env: { region: config.region },
          assetPath: tempAsset(),
          callerToken: 'test-caller-token',
          vpcId: 'vpc-test',
          privateSubnetIds: 'subnet-a',
          privateSubnetAZs: '',
          startUrl: 'https://start.lambda-url.us-east-1.on.aws/',
          stopUrl: 'https://stop.lambda-url.us-east-1.on.aws/',
          statsUrl: 'https://stats.lambda-url.us-east-1.on.aws/',
          envUrl: 'https://env.lambda-url.us-east-1.on.aws/',
        }),
    ).toThrow(/gatewayPrivateSubnetAZs/);
  });

  it('refuses to synthesize without the control plane start URL', () => {
    const app = new cdk.App();
    const config = loadConfig(app, NO_DOTENV);
    expect(
      () =>
        new GatewayStack(app, 'test-gateway', {
          config,
          env: { region: config.region },
          assetPath: tempAsset(),
          callerToken: 'test-caller-token',
          vpcId: 'vpc-test',
          privateSubnetIds: 'subnet-a',
          privateSubnetAZs: 'us-east-1b',
          startUrl: '',
          stopUrl: 'https://stop.lambda-url.us-east-1.on.aws/',
          statsUrl: 'https://stats.lambda-url.us-east-1.on.aws/',
          envUrl: 'https://env.lambda-url.us-east-1.on.aws/',
        }),
    ).toThrow(/gatewayStartUrl/);
  });

  it('refuses to synthesize without the control plane stop URL', () => {
    const app = new cdk.App();
    const config = loadConfig(app, NO_DOTENV);
    expect(
      () =>
        new GatewayStack(app, 'test-gateway', {
          config,
          env: { region: config.region },
          assetPath: tempAsset(),
          callerToken: 'test-caller-token',
          vpcId: 'vpc-test',
          privateSubnetIds: 'subnet-a',
          privateSubnetAZs: 'us-east-1b',
          startUrl: 'https://start.lambda-url.us-east-1.on.aws/',
          stopUrl: '',
          statsUrl: 'https://stats.lambda-url.us-east-1.on.aws/',
          envUrl: 'https://env.lambda-url.us-east-1.on.aws/',
        }),
    ).toThrow(/gatewayStopUrl/);
  });

  it('refuses to synthesize without the control plane stats URL', () => {
    const app = new cdk.App();
    const config = loadConfig(app, NO_DOTENV);
    expect(
      () =>
        new GatewayStack(app, 'test-gateway', {
          config,
          env: { region: config.region },
          assetPath: tempAsset(),
          callerToken: 'test-caller-token',
          vpcId: 'vpc-test',
          privateSubnetIds: 'subnet-a',
          privateSubnetAZs: 'us-east-1b',
          startUrl: 'https://start.lambda-url.us-east-1.on.aws/',
          stopUrl: 'https://stop.lambda-url.us-east-1.on.aws/',
          statsUrl: '',
          envUrl: 'https://env.lambda-url.us-east-1.on.aws/',
        }),
    ).toThrow(/gatewayStatsUrl/);
  });

  it('refuses to synthesize without the control plane env URL', () => {
    const app = new cdk.App();
    const config = loadConfig(app, NO_DOTENV);
    expect(
      () =>
        new GatewayStack(app, 'test-gateway', {
          config,
          env: { region: config.region },
          assetPath: tempAsset(),
          callerToken: 'test-caller-token',
          vpcId: 'vpc-test',
          privateSubnetIds: 'subnet-a',
          privateSubnetAZs: 'us-east-1b',
          startUrl: 'https://start.lambda-url.us-east-1.on.aws/',
          stopUrl: 'https://stop.lambda-url.us-east-1.on.aws/',
          statsUrl: 'https://stats.lambda-url.us-east-1.on.aws/',
          envUrl: '',
        }),
    ).toThrow(/gatewayEnvUrl/);
  });

  it('refuses to synthesize when the zones do not match the ids', () => {
    const app = new cdk.App();
    const config = loadConfig(app, NO_DOTENV);
    expect(
      () =>
        new GatewayStack(app, 'test-gateway', {
          config,
          env: { region: config.region },
          assetPath: tempAsset(),
          callerToken: 'test-caller-token',
          vpcId: 'vpc-test',
          privateSubnetIds: 'subnet-a,subnet-b',
          privateSubnetAZs: 'us-east-1b',
          startUrl: 'https://start.lambda-url.us-east-1.on.aws/',
          stopUrl: 'https://stop.lambda-url.us-east-1.on.aws/',
          statsUrl: 'https://stats.lambda-url.us-east-1.on.aws/',
          envUrl: 'https://env.lambda-url.us-east-1.on.aws/',
        }),
    ).toThrow(/one availability zone per subnet id/);
  });
});
