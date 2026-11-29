import * as cdk from 'aws-cdk-lib';
import { Match, Template } from 'aws-cdk-lib/assertions';
import * as fs from 'fs';
import * as os from 'os';
import * as path from 'path';
import { describe, expect, it } from 'vitest';
import { GatewayStack } from '../lib/gateway-stack';
import { loadConfig } from '../lib/config';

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
  overrides: { assetPath?: string; callerToken?: string; vpcId?: string; vpcSubnetIds?: string; vpcSubnetAZs?: string } = {},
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
      vpcSubnetIds: overrides.vpcSubnetIds ?? 'subnet-a,subnet-b',
      vpcSubnetAZs: overrides.vpcSubnetAZs ?? 'us-east-1b,us-east-1c',
    }),
  );
}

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
          SPINLOOP_API_TOKEN: 'test-caller-token',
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

    // The function is attached to the control plane's public subnets, with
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

  it('scopes the function role to the two control-plane calls it makes', () => {
    const template = gatewayTemplate();

    // Invoke the start and stats functions (via Function URL) for a wake and a
    // status read, and describe the control-plane stack for discovery.
    template.hasResourceProperties('AWS::IAM::Policy', {
      PolicyDocument: {
        Statement: Match.arrayWith([
          Match.objectLike({
            Action: 'lambda:InvokeFunctionUrl',
            Resource: Match.arrayWith([
              { 'Fn::ImportValue': 'cloud-vm-llm:StartFnArn' },
              { 'Fn::ImportValue': 'cloud-vm-llm:StatsFnArn' },
            ]),
          }),
          Match.objectLike({
            Action: 'lambda:InvokeFunction',
            Resource: Match.arrayWith([
              { 'Fn::ImportValue': 'cloud-vm-llm:StartFnArn' },
              { 'Fn::ImportValue': 'cloud-vm-llm:StatsFnArn' },
            ]),
          }),
          Match.objectLike({
            Action: 'cloudformation:DescribeStacks',
            Resource: { 'Fn::ImportValue': 'cloud-vm-llm:StackArn' },
          }),
        ]),
      },
    });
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
          vpcSubnetIds: 'subnet-a',
          vpcSubnetAZs: 'us-east-1b',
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
          vpcSubnetIds: 'subnet-a',
          vpcSubnetAZs: 'us-east-1b',
        }),
    ).toThrow(/SPINLOOP_API_TOKEN/);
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
          vpcSubnetIds: 'subnet-a',
          vpcSubnetAZs: 'us-east-1b',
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
          vpcSubnetIds: '',
          vpcSubnetAZs: 'us-east-1b',
        }),
    ).toThrow(/gatewaySubnetIds/);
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
          vpcSubnetIds: ' , ,',
          vpcSubnetAZs: 'us-east-1b',
        }),
    ).toThrow(/at least one public subnet/);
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
          vpcSubnetIds: 'subnet-a',
          vpcSubnetAZs: '',
        }),
    ).toThrow(/gatewaySubnetAZs/);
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
          vpcSubnetIds: 'subnet-a,subnet-b',
          vpcSubnetAZs: 'us-east-1b',
        }),
    ).toThrow(/one availability zone per subnet id/);
  });
});
