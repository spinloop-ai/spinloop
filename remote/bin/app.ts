import * as cdk from 'aws-cdk-lib';
import { loadConfig, loadGatewayConfig } from '../lib/config';
import { GatewayStack } from '../lib/gateway-stack';
import { ImageStack } from '../lib/image-stack';
import { LlmStack } from '../lib/llm-stack';

const app = new cdk.App();
const config = loadConfig(app);
const env = { region: config.region };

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

// The gateway stack — the spinloop fleet gateway hosted on AWS Lambda. It is
// always synthesized so `cdk destroy cloud-vm-llm-gateway` can find and delete
// it; when the deploy has not passed the function ZIP (`-c gatewayAsset=<path>`)
// the stack is synthesized in destroy-only mode, which evaluates nothing about
// the deployment. The gateway is never deployed by the control-plane deploy.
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
