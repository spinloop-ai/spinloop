import { spawnSync } from 'child_process';
import * as fs from 'fs';
import * as os from 'os';
import * as path from 'path';
import { describe, expect, it } from 'vitest';

const remoteRoot = path.join(__dirname, '..');
const tsx = path.join(remoteRoot, 'node_modules', '.bin', 'tsx');

interface SynthResult {
  status: number | null;
  stdout: string;
  stderr: string;
  outdir: string;
}

function synthApp(context: Record<string, unknown>, stackName?: string): SynthResult {
  const outdir = fs.mkdtempSync(path.join(os.tmpdir(), 'cloud-vm-llm-app-test-'));
  const env: NodeJS.ProcessEnv = {
    ...process.env,
    CDK_CONTEXT_JSON: JSON.stringify(context),
    CDK_OUTDIR: outdir,
  };
  if (stackName === undefined) {
    delete env.CDK_DEFAULT_STACK_NAME;
  } else {
    env.CDK_DEFAULT_STACK_NAME = stackName;
  }

  const result = spawnSync(tsx, ['bin/app.ts'], {
    cwd: remoteRoot,
    env,
    encoding: 'utf8',
  });
  return {
    status: result.status,
    stdout: String(result.stdout ?? ''),
    stderr: String(result.stderr ?? ''),
    outdir,
  };
}

function factoryTemplate(outdir: string): {
  Resources?: Record<string, { Type?: string }>;
} {
  const templatePath = path.join(outdir, 'cloud-vm-llm-factory.template.json');
  return JSON.parse(fs.readFileSync(templatePath, 'utf8')) as {
    Resources?: Record<string, { Type?: string }>;
  };
}

function tempFactoryAsset(): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'cloud-vm-llm-app-asset-'));
  fs.writeFileSync(path.join(dir, 'bootstrap'), '#!/bin/sh\n');
  return dir;
}

describe('CDK app factory modes', () => {
  it('synthesizes factory-only mode outside us-east-1 without control-plane AZ validation', () => {
    const result = synthApp({ region: 'eu-west-2', factoryDestroy: 'true' });

    expect(result.status).toBe(0);
    expect(Object.keys(factoryTemplate(result.outdir).Resources ?? {})).toHaveLength(0);
  });

  it('lets explicit factoryDestroy=true override persisted deploy context', () => {
    const result = synthApp({
      factoryDestroy: 'true',
      factoryAsset: '/persisted/factory.zip',
    });

    expect(result.status).toBe(0);
    expect(Object.keys(factoryTemplate(result.outdir).Resources ?? {})).toHaveLength(0);
  });

  it('does not turn a normal factory deploy into destroy mode from the stack-name hint', () => {
    const result = synthApp(
      {
        factoryAsset: tempFactoryAsset(),
        factoryApiTokenSecretArn:
          'arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-api',
        factoryRuntimeEnvironmentSecretArn:
          'arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-runtime',
        factorySupervisorImage: 'public.ecr.aws/docker/library/amazon/amazon-ecs-python:3.11',
        factoryGatewayUrl: 'https://gateway.test',
        factoryWorkspaceBucket: 'factory-workspaces-test',
      },
      'cloud-vm-llm-factory',
    );

    expect(result.status).toBe(0);
    const resources = Object.values(factoryTemplate(result.outdir).Resources ?? {});
    expect(resources.some((resource) => resource.Type === 'AWS::Lambda::Function')).toBe(true);
  });

  it('forwards AgentCore dispatch and runtime metadata without Fargate inputs', () => {
    const runtimeArn =
      'arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc';
    const result = synthApp({
      factoryAsset: tempFactoryAsset(),
      factoryApiTokenSecretArn:
        'arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-api',
      factoryDispatch: 'agentcore',
      factoryGatewayUrl: 'https://gateway.test',
      factoryWorkspaceBucket: 'factory-workspaces-test',
      factoryRuntimeArn: runtimeArn,
      factoryRuntimeQualifier: 'DEFAULT',
      factoryRuntimeRegion: 'us-east-1',
      factoryRuntimeTarget: 'default',
      factoryApiSecretArn:
        'arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123',
      factoryApiUrl: 'https://factory.test',
    });

    expect(result.status).toBe(0);
    const template = factoryTemplate(result.outdir);
    const resources = Object.values(template.Resources ?? {});
    expect(resources.some((resource) => resource.Type === 'AWS::ECS::Cluster')).toBe(false);
    const pipe = resources.find((resource) => resource.Type === 'AWS::Pipes::Pipe');
    expect(JSON.stringify(template)).toContain(runtimeArn);
    expect(JSON.stringify(pipe)).toContain('REQUEST_RESPONSE');
    expect(JSON.stringify(pipe)).toContain('$.dynamodb.NewImage.attemptId.S');
  });
});
