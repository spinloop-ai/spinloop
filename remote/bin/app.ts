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

// The gateway stack — the spinloop fleet gateway hosted on AWS Lambda. Only
// synthesized when `spinloop cloud gateway deploy` passes the function ZIP
// (`-c gatewayAsset=<path>`): the gateway is not part of the control-plane
// deploy, and its asset is a per-deploy build, not a stack default.
const gatewayAsset = app.node.tryGetContext('gatewayAsset');
if (gatewayAsset) {
  const gatewayConfig = loadGatewayConfig(app);
  new GatewayStack(app, 'cloud-vm-llm-gateway', {
    config,
    assetPath: String(gatewayAsset),
    callerToken: gatewayConfig.callerToken,
    vpcId: gatewayConfig.vpcId,
    vpcSubnetIds: gatewayConfig.vpcSubnetIds,
    vpcSubnetAZs: gatewayConfig.vpcSubnetAZs,
    env,
    description: 'The spinloop fleet gateway, hosted on AWS Lambda',
  });
}
