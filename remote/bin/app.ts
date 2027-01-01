import * as cdk from 'aws-cdk-lib';
import { loadConfig, loadGatewayConfig } from '../lib/config';
import { FactoryStack } from '../lib/factory-stack';
import { GatewayStack } from '../lib/gateway-stack';
import { ImageStack } from '../lib/image-stack';
import { LlmStack } from '../lib/llm-stack';

const app = new cdk.App();
const factoryContext = (key: string): string | undefined => {
  const value = app.node.tryGetContext(key);
  return value === undefined ? undefined : String(value);
};
const factoryContextKeys = [
  'factoryAsset',
  'factorySupervisorImage',
  'factorySupervisorAsset',
  'factoryTableName',
  'factoryTableExisting',
  'factoryTableStreamArn',
  'factoryLogBucketName',
  'factoryLogBucketExisting',
  'factoryNamespace',
  'factoryLogPrefix',
  'factoryGatewayUrl',
  'factoryDispatch',
  'factoryRuntimeArn',
  'factoryRuntimeQualifier',
  'factoryRuntimeRegion',
  'factoryRuntimeTarget',
  'factoryApiSecretArn',
  'factoryApiUrl',
  'factoryWorkspaceBucket',
  'factoryWorkspacePrefix',
  'factoryVpcId',
  'factoryPrivateSubnetIds',
  'factoryPrivateSubnetAZs',
  'factoryApiTokenSecretArn',
  'factoryRuntimeEnvironmentSecretArn',
] as const;
const factoryDeployRequested = factoryContextKeys.some(
  (key) => factoryContext(key) !== undefined,
);
const factoryDestroyExplicitlyRequested = factoryContext('factoryDestroy') === 'true';
const factoryDestroyRequested =
  factoryDestroyExplicitlyRequested ||
  process.env.CDK_DEFAULT_STACK_NAME === 'cloud-vm-llm-factory';
const factoryOnly = factoryDeployRequested || factoryDestroyRequested;

// Factory-only synthesis must not read or emit unrelated control-plane or
// gateway credentials. Normal cloud/gateway synthesis keeps the existing
// behaviour and always includes those stacks.
const config = loadConfig(app, undefined, !factoryOnly, !factoryOnly);
const env = { region: config.region };

if (!factoryOnly) {
  // Per-runner AMI bake pipelines. Deploy rarely — only on an image change —
  // and expect a ~20-40 min build per bake. Decoupled from the control-plane stack:
  // the start Lambda finds AMIs by tag, so there is no CloudFormation
  // dependency.
  new ImageStack(app, 'cloud-vm-llm-image', {
    config,
    env,
    description: 'Bakes the per-runner runtime AMIs for cloud-vm-llm',
  });

  // The account-level control plane `spinloop cloud bootstrap` deploys once:
  // weights bucket, VPC, roles, and the environment-aware lifecycle Lambdas.
  // Environments (EIP + instance each) are created on it by `spinloop cloud
  // deploy`; the scheduled idle sweep covers them all.
  new LlmStack(app, 'cloud-vm-llm', {
    config,
    env,
    description: 'Scale-to-zero LLM control plane (lifecycle Lambdas, weights bucket, VPC)',
  });

  // The gateway stack is always synthesized during normal cloud synthesis so
  // `cdk destroy cloud-vm-llm-gateway` can find and delete it. Factory-only
  // synthesis deliberately skips it and its caller-token path.
  const gatewayAsset = app.node.tryGetContext('gatewayAsset');
  const gatewayConfig = loadGatewayConfig(app);
  new GatewayStack(app, 'cloud-vm-llm-gateway', {
    config,
    assetPath: gatewayAsset ? String(gatewayAsset) : '',
    callerToken: gatewayConfig.callerToken,
    vpcId: gatewayConfig.vpcId,
    privateSubnetIds: gatewayConfig.privateSubnetIds,
    privateSubnetAZs: gatewayConfig.privateSubnetAZs,
    startUrl: gatewayConfig.startUrl,
    stopUrl: gatewayConfig.stopUrl,
    statsUrl: gatewayConfig.statsUrl,
    envUrl: gatewayConfig.envUrl,
    destroyMode: !gatewayAsset,
    env,
    description: 'The spinloop fleet gateway, hosted on AWS Lambda',
  });
}

// The factory is a separate deployment, not part of the control plane. An
// empty stack is synthesized when no deploy inputs are present so `cdk destroy
// cloud-vm-llm-factory` remains available. Supplying any factory context opts
// into normal synthesis and its fail-fast checks.
const factoryAsset = factoryContext('factoryAsset');
const factorySupervisorImage = factoryContext('factorySupervisorImage');
const factorySupervisorAsset = factoryContext('factorySupervisorAsset');

new FactoryStack(app, 'cloud-vm-llm-factory', {
  config,
  assetPath: factoryAsset ?? '',
  apiTokenSecretArn: factoryContext('factoryApiTokenSecretArn'),
  supervisorImage: factorySupervisorImage,
  supervisorAssetPath: factorySupervisorAsset,
  tableName: factoryContext('factoryTableName'),
  tableExisting: factoryContext('factoryTableExisting') === 'true',
  tableStreamArn: factoryContext('factoryTableStreamArn'),
  logBucketName: factoryContext('factoryLogBucketName'),
  logBucketExisting: factoryContext('factoryLogBucketExisting') === 'true',
  namespace: factoryContext('factoryNamespace'),
  logPrefix: factoryContext('factoryLogPrefix'),
  gatewayUrl: factoryContext('factoryGatewayUrl'),
  dispatch: factoryContext('factoryDispatch') as 'fargate' | 'agentcore' | undefined,
  runtimeArn: factoryContext('factoryRuntimeArn'),
  runtimeQualifier: factoryContext('factoryRuntimeQualifier'),
  runtimeRegion: factoryContext('factoryRuntimeRegion'),
  runtimeTarget: factoryContext('factoryRuntimeTarget'),
  factoryApiSecretArn: factoryContext('factoryApiSecretArn'),
  factoryApiUrl: factoryContext('factoryApiUrl'),
  workspaceBucket: factoryContext('factoryWorkspaceBucket'),
  workspacePrefix: factoryContext('factoryWorkspacePrefix'),
  runtimeEnvironmentSecretArn: factoryContext('factoryRuntimeEnvironmentSecretArn'),
  vpcId: factoryContext('factoryVpcId'),
  privateSubnetIds: factoryContext('factoryPrivateSubnetIds'),
  privateSubnetAZs: factoryContext('factoryPrivateSubnetAZs'),
  // An explicit destroy wins over persisted deploy context. The stack-name
  // hint alone must not turn a normal deploy:factory into an empty stack.
  destroyMode: factoryDestroyExplicitlyRequested || !factoryDeployRequested,
  env,
  description: 'The spinloop hosted factory API and selected dispatch compute',
});
