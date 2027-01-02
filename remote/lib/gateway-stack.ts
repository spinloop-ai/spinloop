import * as cdk from 'aws-cdk-lib';
import {
  aws_ec2 as ec2,
  aws_iam as iam,
  aws_lambda as lambda,
  aws_logs as logs,
  aws_ssm as ssm,
} from 'aws-cdk-lib';
import { Construct } from 'constructs';
import { type LlmConfig } from './config';

export interface GatewayStackProps extends cdk.StackProps {
  config: LlmConfig;
  /**
   * Path to the function ZIP — the gateway binary plus the fleet file it serves
   * (and the Spinloop sources the file names), staged by
   * `spinloop gateway deploy`. Required for a deploy: the stack refuses
   * to synthesize without it, rather than deploy a function with no gateway
   * in it. Unused when destroying.
   */
  assetPath: string;
  /**
   * The gateway's caller token. Set as the function's SPINLOOP_GATEWAY_API_TOKEN
   * environment variable — the only token a Function URL caller presents.
   * Never appears in the ZIP, the stack outputs or the logs.
   */
  callerToken: string;
  /**
   * Destroy-only synthesis: the stack exists so `cdk destroy` can find and
   * delete it. Nothing about the deployment is re-evaluated — no asset, no
   * fail-fast, no VPC import — because the destroy deletes the stack by name
   * and never deploys the synthesized template.
   */
  destroyMode?: boolean;
  /**
   * The control plane's VPC — the gateway's function runs in it, so the
   * gateway and every engine it serves share one network. The deploy reads
   * it from the control-plane stack's outputs and passes it through as a
   * literal. Required: the stack refuses to synthesize without it.
   */
  vpcId: string;
  /**
   * The control plane's private subnet ids in that VPC — the gateway's function runs in the
   * private subnets, routed through the NAT gateway, so it reaches the
   * engines over the VPC network and the control-plane functions over the
   * internet. The deploy reads them from the control-plane stack's outputs
   * and passes them through as a literal comma-separated list. Required: the
   * stack refuses to synthesize without it.
   */
  privateSubnetIds: string;
  /**
   * The availability zones of those subnets, comma-separated and in the same
   * order — the stack's attribute import needs them to match the ids.
   * Required: the stack refuses to synthesize without them.
   */
  privateSubnetAZs: string;
  /**
   * The control plane's start function URL — the gateway's status and wake
   * calls go through it. Baked into the function's environment as
   * SPINLOOP_CLOUD_START_URL, which states the plane outright (no
   * CloudFormation read at runtime). Required.
   */
  startUrl: string;
  /**
   * The control plane's stop function URL — SPINLOOP_CLOUD_STOP_URL. Required:
   * a complete set of endpoint variables is a plane in its own right.
   */
  stopUrl: string;
  /**
   * The control plane's stats function URL — SPINLOOP_CLOUD_STATS_URL.
   * Required: the gateway's fan-out reads the stats reply for running nodes.
   */
  statsUrl: string;
  /**
   * The control plane's env function URL — SPINLOOP_CLOUD_ENV_URL. Required:
   * the gateway reads each cloud node's engine key from it.
   */
  envUrl: string;
}

/**
 * The gateway stack — the spinloop fleet gateway hosted on AWS Lambda.
 *
 * It holds one custom-runtime Lambda (the Go gateway binary) behind a Lambda
 * Function URL, and nothing else: no instances, no environments, no EIP. The
 * URL is the only address the fleet is served under, configured for
 * RESPONSE_STREAM so a streamed engine reply passes through as it is produced,
 * exactly as the foreground gateway serves it. Authentication is the gateway's
 * own bearer token — the URL's auth is NONE, so the caller's gate is the same
 * as any other hosting of the gateway.
 *
 * The function is VPC-attached to the control plane's VPC, in its private
 * subnets — routed through the NAT gateway, so the gateway reaches the
 * control-plane functions over the internet and the engines over the VPC
 * network. It reaches a deployed cloud node through its own security group —
 * the engines' per-environment security groups admit the gateway's security
 * group, alongside the deploying machine's CIDR — so the gateway never
 * depends on an address the deploying machine happens to be at. The plane is
 * stated outright in the function's environment (the start and stop URLs are
 * a complete set, and the stats URL rides along), so the gateway never reads
 * the stack at runtime. The function's role is scoped to what the gateway
 * needs to do: invoke the control-plane functions it calls. Nothing else.
 */
export class GatewayStack extends cdk.Stack {
  constructor(scope: Construct, id: string, props: GatewayStackProps) {
    super(scope, id, props);
    const cfg = props.config;

    // Destroy-only synthesis: the stack exists so `cdk destroy` can find and
    // delete it. Nothing about the deployment is re-evaluated — no asset, no
    // fail-fast, no VPC import — because the destroy deletes the stack by
    // name and never deploys the synthesized template.
    if (props.destroyMode) {
      return;
    }

    if (!props.assetPath) {
      throw new Error(
        'the gateway stack needs the function ZIP (the gateway binary and fleet file) — pass -c gatewayAsset=<path-to-zip>',
      );
    }
    if (!props.callerToken) {
      throw new Error(
        'the gateway stack needs the caller token — set SPINLOOP_GATEWAY_API_TOKEN or OPENAI_API_KEY in the environment, or pass -c gatewayCallerToken=<token>',
      );
    }
    if (!props.vpcId) {
      throw new Error(
        'the gateway stack needs the control plane VPC — pass -c gatewayVpcId=<id> (the deploy reads it from the control-plane stack outputs)',
      );
    }
    if (!props.privateSubnetIds) {
      throw new Error(
        'the gateway stack needs the control plane private subnets — pass -c gatewayPrivateSubnetIds=<id,id,...> (the deploy reads them from the control-plane stack outputs)',
      );
    }
    if (!props.privateSubnetAZs) {
      throw new Error(
        'the gateway stack needs the control plane private subnet zones — pass -c gatewayPrivateSubnetAZs=<az,az,...> (the deploy reads them from the control-plane stack outputs)',
      );
    }
    if (!props.startUrl) {
      throw new Error(
        'the gateway stack needs the control plane start URL — pass -c gatewayStartUrl=<url> (the deploy reads it from the control-plane stack outputs)',
      );
    }
    if (!props.stopUrl) {
      throw new Error(
        'the gateway stack needs the control plane stop URL — pass -c gatewayStopUrl=<url> (the deploy reads it from the control-plane stack outputs)',
      );
    }
    if (!props.statsUrl) {
      throw new Error(
        'the gateway stack needs the control plane stats URL — pass -c gatewayStatsUrl=<url> (the deploy reads it from the control-plane stack outputs)',
      );
    }
    if (!props.envUrl) {
      throw new Error(
        'the gateway stack needs the control plane env URL — pass -c gatewayEnvUrl=<url> (the deploy reads it from the control-plane stack outputs)',
      );
    }

    // The control plane's functions, imported from the control-plane stack's
    // outputs. The CLI refuses to deploy when the plane is not deployed, so
    // the import resolves at deploy time.
    const startFnArn = cdk.Fn.importValue('cloud-vm-llm:StartFnArn');
    const statsFnArn = cdk.Fn.importValue('cloud-vm-llm:StatsFnArn');
    const envFnArn = cdk.Fn.importValue('cloud-vm-llm:EnvFnArn');

    // The control plane's VPC — the gateway runs in it, in the private subnets
    // routed through the NAT gateway, so the gateway and every engine it
    // serves share one network. The ids are literals from the CLI (read from
    // the control-plane stack's outputs), so this is an attribute import, not
    // a lookup.
    const subnetIds = props.privateSubnetIds
      .split(',')
      .map((id) => id.trim())
      .filter(Boolean);
    const subnetAzs = props.privateSubnetAZs
      .split(',')
      .map((az) => az.trim())
      .filter(Boolean);
    if (subnetIds.length === 0) {
      throw new Error(
        'the gateway stack needs at least one private subnet id — pass -c gatewayPrivateSubnetIds=<id,id,...>',
      );
    }
    if (subnetAzs.length !== subnetIds.length) {
      throw new Error(
        `the gateway stack needs one availability zone per subnet id (got ${subnetIds.length} ids, ${subnetAzs.length} zones) — pass -c gatewayPrivateSubnetAZs=<az,az,...> in the same order`,
      );
    }
    const vpc = ec2.Vpc.fromVpcAttributes(this, 'Vpc', {
      vpcId: props.vpcId,
      availabilityZones: subnetAzs,
      privateSubnetIds: subnetIds,
    });

    // The gateway's own security group: no ingress (the Function URL is
    // reached through the Lambda service, not the VPC network), all outbound —
    // the gateway reaches the engines over the VPC network and the
    // control-plane functions over the internet through the NAT gateway.
    const gatewaySg = new ec2.SecurityGroup(this, 'GatewaySg', {
      vpc,
      description: 'The spinloop gateway - outbound to the engines and the control plane',
      allowAllOutbound: true,
    });

    // The deploy Lambda reads this to admit the gateway on every environment's
    // ingress, alongside the deploying machine. The parameter is destroyed
    // with the stack, so a torn-down gateway stops being admitted.
    new ssm.StringParameter(this, 'GatewaySgId', {
      parameterName: '/cloud-vm-llm/gateway/security-group-id',
      stringValue: gatewaySg.securityGroupId,
    });

    const gatewayLogGroup = new logs.LogGroup(this, 'GatewayFnLogGroup', {
      logGroupName: '/cloud-vm-llm/lambda/gateway',
      retention: cfg.lambdaLogRetentionDays as logs.RetentionDays,
      removalPolicy: cdk.RemovalPolicy.DESTROY,
    });

    const gatewayFn = new lambda.Function(this, 'GatewayFn', {
      description: 'The spinloop fleet gateway, hosted on AWS Lambda',
      runtime: lambda.Runtime.PROVIDED_AL2,
      architecture: lambda.Architecture.ARM_64,
      code: lambda.Code.fromAsset(props.assetPath),
      // The runtime's entrypoint is `bootstrap`, invoked with no arguments;
      // CDK requires a handler string for custom runtimes, which Lambda
      // ignores (the ZIP's bootstrap binary is what runs).
      handler: 'bootstrap',
      // 15 min — the gateway's wake timeout (default 5 min) plus margin, so a
      // request held for a wake is not cut off by the function's own limit.
      timeout: cdk.Duration.seconds(900),
      memorySize: 512,
      logGroup: gatewayLogGroup,
      environment: {
        SPINLOOP_LAMBDA: '1',
        SPINLOOP_GATEWAY_API_TOKEN: props.callerToken,
        // The plane is stated outright: a complete set of endpoint variables
        // is a plane in its own right, so the gateway never reads the stack
        // at runtime and needs no CloudFormation permission.
        SPINLOOP_CLOUD_START_URL: props.startUrl,
        SPINLOOP_CLOUD_STOP_URL: props.stopUrl,
        SPINLOOP_CLOUD_STATS_URL: props.statsUrl,
        SPINLOOP_CLOUD_ENV_URL: props.envUrl,
      },
      vpc,
      vpcSubnets: { subnets: vpc.privateSubnets },
      securityGroups: [gatewaySg],
    });

    // Invoke the control-plane functions the gateway calls: the start function
    // for a wake, the stats function for status and metrics, the env function
    // for each cloud node's engine key (the env function reads the secret
    // itself, so no Secrets Manager grant is needed here). Both grants are
    // the two permissions Function URL invocation needs (Oct 2025): the URL
    // action and the invocation action behind it.
    gatewayFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['lambda:InvokeFunctionUrl'],
        resources: [startFnArn, statsFnArn, envFnArn],
        conditions: { StringEquals: { 'lambda:FunctionUrlAuthType': 'AWS_IAM' } },
      }),
    );
    gatewayFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['lambda:InvokeFunction'],
        resources: [startFnArn, statsFnArn, envFnArn],
        conditions: { Bool: { 'lambda:InvokedViaFunctionUrl': true } },
      }),
    );

    const gatewayUrl = gatewayFn.addFunctionUrl({
      // The gateway's own bearer token is the only caller gate — the URL's
      // own auth is NONE, as the foreground gateway serves on a public address.
      authType: lambda.FunctionUrlAuthType.NONE,
      // The gateway streams engine replies through; buffered mode would break
      // the streamed-reply contract.
      invokeMode: lambda.InvokeMode.RESPONSE_STREAM,
    });

    new cdk.CfnOutput(this, 'GatewayUrl', { value: gatewayUrl.url });
    new cdk.CfnOutput(this, 'GatewaySecurityGroupId', { value: gatewaySg.securityGroupId });
    new cdk.CfnOutput(this, 'Region', { value: this.region });
  }
}
