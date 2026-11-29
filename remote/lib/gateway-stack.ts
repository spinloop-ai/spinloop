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
   * `spinloop cloud gateway deploy`. Required: the stack refuses to synthesize
   * without it, rather than deploy a function with no gateway in it.
   */
  assetPath: string;
  /**
   * The gateway's caller token. Set as the function's SPINLOOP_API_TOKEN
   * environment variable — the only token a Function URL caller presents.
   * Never appears in the ZIP, the stack outputs or the logs.
   */
  callerToken: string;
  /**
   * The control plane's VPC — the gateway's function runs in it, so the
   * gateway and every engine it serves share one network. The deploy reads
   * it from the control-plane stack's outputs and passes it through as a
   * literal. Required: the stack refuses to synthesize without it.
   */
  vpcId: string;
  /**
   * The public subnet ids in that VPC — the gateway's function runs in the
   * same public subnets the engines launch into. The deploy reads them from
   * the control-plane stack's outputs and passes them through as a literal
   * comma-separated list. Required: the stack refuses to synthesize without
   * it.
   */
  vpcSubnetIds: string;
  /**
   * The availability zones of those subnets, comma-separated and in the same
   * order — the stack's attribute import needs them to match the ids.
   * Required: the stack refuses to synthesize without them.
   */
  vpcSubnetAZs: string;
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
 * The function is VPC-attached to the control plane's VPC (public subnets,
 * the same shape the engines launch into). It reaches a deployed cloud node
 * through its own security group — the engines' per-environment security
 * groups admit the gateway's security group, alongside the deploying
 * machine's CIDR — so the gateway never depends on an address the deploying
 * machine happens to be at. The function's role is scoped to what the gateway
 * needs to do: invoke the control-plane functions it calls (start for a wake,
 * stats for status and metrics) and describe the control-plane stack for
 * discovery. Nothing else.
 */
export class GatewayStack extends cdk.Stack {
  constructor(scope: Construct, id: string, props: GatewayStackProps) {
    super(scope, id, props);
    const cfg = props.config;

    if (!props.assetPath) {
      throw new Error(
        'the gateway stack needs the function ZIP (the gateway binary and fleet file) — pass -c gatewayAsset=<path-to-zip>',
      );
    }
    if (!props.callerToken) {
      throw new Error(
        'the gateway stack needs the caller token — set SPINLOOP_API_TOKEN in the environment, or pass -c gatewayCallerToken=<token>',
      );
    }
    if (!props.vpcId) {
      throw new Error(
        'the gateway stack needs the control plane VPC — pass -c gatewayVpcId=<id> (the deploy reads it from the control-plane stack outputs)',
      );
    }
    if (!props.vpcSubnetIds) {
      throw new Error(
        'the gateway stack needs the control plane public subnets — pass -c gatewaySubnetIds=<id,id,...> (the deploy reads them from the control-plane stack outputs)',
      );
    }
    if (!props.vpcSubnetAZs) {
      throw new Error(
        'the gateway stack needs the control plane public subnet zones — pass -c gatewaySubnetAZs=<az,az,...> (the deploy reads them from the control-plane stack outputs)',
      );
    }

    // The control plane's functions and stack, imported from the control-plane
    // stack's outputs. The CLI refuses to deploy when the plane is not
    // deployed, so the import resolves at deploy time.
    const startFnArn = cdk.Fn.importValue('cloud-vm-llm:StartFnArn');
    const statsFnArn = cdk.Fn.importValue('cloud-vm-llm:StatsFnArn');
    const controlPlaneArn = cdk.Fn.importValue('cloud-vm-llm:StackArn');

    // The control plane's VPC — the gateway runs in it, in the public subnets,
    // so the gateway and every engine it serves share one network. The ids
    // are literals from the CLI (read from the control-plane stack's outputs),
    // so this is an attribute import, not a lookup.
    const subnetIds = props.vpcSubnetIds
      .split(',')
      .map((id) => id.trim())
      .filter(Boolean);
    const subnetAzs = props.vpcSubnetAZs
      .split(',')
      .map((az) => az.trim())
      .filter(Boolean);
    if (subnetIds.length === 0) {
      throw new Error(
        'the gateway stack needs at least one public subnet id — pass -c gatewaySubnetIds=<id,id,...>',
      );
    }
    if (subnetAzs.length !== subnetIds.length) {
      throw new Error(
        `the gateway stack needs one availability zone per subnet id (got ${subnetIds.length} ids, ${subnetAzs.length} zones) — pass -c gatewaySubnetAZs=<az,az,...> in the same order`,
      );
    }
    const vpc = ec2.Vpc.fromVpcAttributes(this, 'Vpc', {
      vpcId: props.vpcId,
      availabilityZones: subnetAzs,
      publicSubnetIds: subnetIds,
    });

    // The gateway's own security group: no ingress (the Function URL is
    // reached through the Lambda service, not the VPC network), all outbound —
    // the gateway reaches the engines over the public EIP and the
    // control-plane functions over the internet.
    const gatewaySg = new ec2.SecurityGroup(this, 'GatewaySg', {
      vpc,
      description: 'The spinloop gateway — outbound to the engines and the control plane',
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
        SPINLOOP_API_TOKEN: props.callerToken,
      },
      vpc,
      vpcSubnets: { subnetType: ec2.SubnetType.PUBLIC },
      // The control plane's VPC is public subnets with no NAT (the engines
      // launch into the same shape), so the gateway needs to be allowed into
      // public subnets to reach the engines' public EIPs and the internet.
      allowPublicSubnet: true,
      securityGroups: [gatewaySg],
    });

    // Invoke the control-plane functions the gateway calls: the start function
    // for a wake, the stats function for status and metrics. Both grants are
    // the two permissions Function URL invocation needs (Oct 2025): the URL
    // action and the invocation action behind it.
    gatewayFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['lambda:InvokeFunctionUrl'],
        resources: [startFnArn, statsFnArn],
        conditions: { StringEquals: { 'lambda:FunctionUrlAuthType': 'AWS_IAM' } },
      }),
    );
    gatewayFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['lambda:InvokeFunction'],
        resources: [startFnArn, statsFnArn],
        conditions: { Bool: { 'lambda:InvokedViaFunctionUrl': true } },
      }),
    );

    // Plane discovery: the gateway resolves the control plane from the
    // control-plane stack's outputs, the same way every other fleet client does.
    gatewayFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['cloudformation:DescribeStacks'],
        resources: [controlPlaneArn],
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
