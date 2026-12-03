import * as cdk from 'aws-cdk-lib';
import {
  aws_ec2 as ec2,
  aws_events as events,
  aws_events_targets as targets,
  aws_iam as iam,
  aws_lambda as lambda,
  aws_lambda_nodejs as nodejs,
  aws_logs as logs,
  aws_s3 as s3,
  aws_s3_assets as s3assets,
  aws_scheduler as scheduler,
  aws_secretsmanager as secretsmanager,
  aws_ssm as ssm,
} from 'aws-cdk-lib';
import { Construct } from 'constructs';
import { buildSync } from 'esbuild';
import * as fs from 'fs';
import * as os from 'os';
import * as path from 'path';
import { SEED_LOG_GROUP } from '../lambda/shared/seed/contract';
import { logGroupEnvVar, type Runner, RUNNERS } from '../lambda/shared/deploy-config';
import {
  AMI_ROLE_TAG_KEY,
  AMI_ROLE_TAG_VALUE,
  AMI_RUNNER_TAG_KEY,
  type LlmConfig,
} from './config';

export interface LlmStackProps extends cdk.StackProps {
  config: LlmConfig;
}

// Instances the start Lambda launches carry this tag; the idle/status Lambdas
// find managed instances by it. Which *environment* an instance belongs to is
// a second tag (cloud-vm-llm:env), applied at launch.
const TAG_KEY = 'cloud-vm-llm';
const TAG_VALUE = 'endpoint';
/** Seed instances carry the same key with this value, so the two sweeps never overlap. */
const SEED_TAG_VALUE = 'seed';

/**
 * Bundle the seeder to a single file and hand back its path to publish.
 *
 * Done at synth time, in the stack, for the same reason `NodejsFunction` does
 * it internally: it removes any ordering hazard between a `pnpm build` step and
 * `cdk deploy`, and ties the published bundle to the stack version that
 * references it. The instance then fetches one file with the AWS CLI it already
 * has, so nothing needs baking into an image.
 *
 * The path returned must be the file itself, not its directory: `s3assets.Asset`
 * zips a directory path before publishing, and the instance's `aws s3 cp`
 * expects to run the fetched object directly as `node /opt/seed.mjs` — handed a
 * zip instead, node fails on the "PK" magic bytes as a syntax error.
 */
function bundleSeeder(): string {
  const outdir = fs.mkdtempSync(path.join(os.tmpdir(), 'seeder-bundle-'));
  const outfile = path.join(outdir, 'seed.mjs');
  buildSync({
    entryPoints: [path.join(__dirname, '..', 'seeder', 'src', 'index.ts')],
    outfile,
    bundle: true,
    platform: 'node',
    format: 'esm',
    target: 'node20',
    // The AWS SDK is bundled rather than assumed: AL2023 ships the AWS CLI, not
    // the JavaScript SDK, and the point of this design is that nothing is baked.
    banner: {
      js: "import{createRequire as __cr}from'node:module';const require=__cr(import.meta.url);",
    },
  });
  return outfile;
}

/**
 * The account-level control plane — deployed once by `spinloop cloud bootstrap`,
 * analogous to `cdk bootstrap`. It holds what every environment reuses: the
 * weights bucket, the VPC, the shared IAM roles, and the environment-aware
 * lifecycle Lambdas (start/stop/deploy). It creates NO Elastic IP and NO
 * instance: an environment — its EIP, security group (per-env allowed CIDR),
 * API-key secret and SSM state — is created on demand by the deploy Lambda
 * when `spinloop cloud deploy` names it, and the same shared Lambdas then
 * start, stop and idle-monitor every environment's instance in the account.
 */
export class LlmStack extends cdk.Stack {
  constructor(scope: Construct, id: string, props: LlmStackProps) {
    super(scope, id, props);
    const cfg = props.config;

    // Where the weights live in S3, shared by all environments: one model
    // seeded once (under models/<runner>/<modelId>[/<quant>]/) serves every
    // environment that names it.
    const weightsBucket = new s3.Bucket(this, 'Weights', {
      // Retain on destroy — the weights are ~30 GB and re-seeding takes time.
      removalPolicy: cdk.RemovalPolicy.RETAIN,
      encryption: s3.BucketEncryption.S3_MANAGED,
      blockPublicAccess: s3.BlockPublicAccess.BLOCK_ALL,
      enforceSSL: true,
    });

    // One public subnet per g6e AZ, so the start Lambda has a target in each
    // zone to try — the engines launch into these and get public IPs directly.
    // One private subnet per AZ beside them, each routed through a NAT gateway
    // (one per AZ), for the Lambdas that run in the VPC: the gateway and the
    // control plane's start, stop and stats Lambdas. A Lambda attached to a
    // public subnet gets no internet access, so the lifecycle Lambdas (whose
    // whole job is AWS API calls plus a call to the daemon over the VPC
    // network) ride the private subnets like the gateway — the NAT gateway
    // gives them internet access, and the private network reaches the daemons.
    const vpc = new ec2.Vpc(this, 'Vpc', {
      availabilityZones: cfg.availabilityZones,
      restrictDefaultSecurityGroup: false,
      subnetConfiguration: [
        { name: 'public', subnetType: ec2.SubnetType.PUBLIC },
        { name: 'private', subnetType: ec2.SubnetType.PRIVATE_WITH_EGRESS },
      ],
    });

    // The disposable seed instance's security group: outbound only (Hugging
    // Face + S3), no ingress. Environment security groups — the ones with a
    // per-env allowed CIDR — are created by the deploy Lambda, not here.
    const seedSg = new ec2.SecurityGroup(this, 'SeedSg', {
      vpc,
      description: 'cloud-vm-llm seed instance - outbound only',
      allowAllOutbound: true,
    });

    // The control plane's own security group: the start, stop and stats
    // Lambdas run VPC-attached in the private subnets (with the gateway), so
    // their AWS API calls reach the internet through the NAT gateway while
    // their calls to the daemons ride the private network. Outbound only, no
    // ingress — like the gateway's one security group. Its id is recorded in a
    // well-known SSM parameter the deploy Lambda reads best-effort, so the
    // environment ingress admits it alongside the deploying CIDR and the
    // gateway's security group.
    const controlPlaneSg = new ec2.SecurityGroup(this, 'ControlPlaneSg', {
      vpc,
      description: 'The spinloop control plane - outbound to the engines and the daemons',
      allowAllOutbound: true,
    });

    // The deploy Lambda reads this to admit the control plane on every
    // environment's ingress, alongside the deploying machine and the gateway.
    // The parameter is destroyed with the stack, so a torn-down control plane
    // stops being admitted.
    new ssm.StringParameter(this, 'ControlPlaneSgId', {
      parameterName: '/cloud-vm-llm/control-plane/security-group-id',
      stringValue: controlPlaneSg.securityGroupId,
    });

    // Optional Hugging Face token, used only by the seed job for gated repos.
    // Shared: seeding fills the shared bucket, whichever environment asked.
    let hfSecret: secretsmanager.Secret | undefined;
    if (cfg.hfToken) {
      hfSecret = new secretsmanager.Secret(this, 'HfToken', {
        description: 'Hugging Face token used only when seeding weights to S3',
        secretStringValue: cdk.SecretValue.unsafePlainText(cfg.hfToken),
      });
    }

    // ARN patterns for the per-environment resources the Lambdas create and
    // read at runtime: /cloud-vm-llm/<env>/* SSM parameters and
    // cloud-vm-llm/<env>/api-key secrets.
    const envParamArn = `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:parameter/cloud-vm-llm/*`;
    const envSecretArn = `arn:${cdk.Aws.PARTITION}:secretsmanager:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:secret:cloud-vm-llm/*`;

    // Where the runtime instances ship logs: one group per engine (the engine's
    // own stdout/stderr) and one for the boot log (the user-data script's
    // output, which holds the pre-engine steps like the weights S3 pull). Each
    // instance writes a stream named <env>/<instance-id>, so a terminated
    // instance's logs outlive it and are grouped by environment. Pre-created
    // here — not by the agent at first write — so retention and teardown are
    // managed infrastructure. Retention is short by default (see config).
    const logRetention = cfg.logRetentionDays as logs.RetentionDays;
    // One engine log group per runner, driven by RUNNERS so a new runner gets
    // its group (and the wiring below) for free. The logical id capitalises
    // the runner name, matching the ids the groups were first created under.
    const engineLogGroups = Object.fromEntries(
      RUNNERS.map((runner) => [
        runner,
        new logs.LogGroup(this, `${runner.charAt(0).toUpperCase()}${runner.slice(1)}LogGroup`, {
          logGroupName: `/cloud-vm-llm/${runner}`,
          retention: logRetention,
          removalPolicy: cdk.RemovalPolicy.DESTROY,
        }),
      ]),
    ) as Record<Runner, logs.LogGroup>;
    const bootLogGroup = new logs.LogGroup(this, 'BootLogGroup', {
      logGroupName: '/cloud-vm-llm/boot',
      retention: logRetention,
      removalPolicy: cdk.RemovalPolicy.DESTROY,
    });

    // Seed records: progress, outcomes, and the diagnosis of a failed seed
    // after its instance is gone. Kept longer than the engine logs (see
    // config.ts) because they are this account's record of what is in its
    // weights bucket and why.
    const seedLogGroup = new logs.LogGroup(this, 'SeedLogGroup', {
      logGroupName: SEED_LOG_GROUP,
      retention: cfg.seedLogRetentionDays as logs.RetentionDays,
      removalPolicy: cdk.RemovalPolicy.DESTROY,
    });

    // Each control Lambda's own execution log, pre-created for the same reason
    // as the instance log groups above: left to Lambda, the auto-created group
    // gets no retention policy and keeps every invocation forever.
    const lambdaLogRetention = cfg.lambdaLogRetentionDays as logs.RetentionDays;
    const lambdaLogGroup = (id: string, name: string): logs.LogGroup =>
      new logs.LogGroup(this, id, {
        logGroupName: `/cloud-vm-llm/lambda/${name}`,
        retention: lambdaLogRetention,
        removalPolicy: cdk.RemovalPolicy.DESTROY,
      });

    // The seeder program, bundled at synth and published for the instance to
    // fetch. Replaces the boot-script-as-TypeScript-string the seed used to be.
    const seederAsset = new s3assets.Asset(this, 'SeederBundle', { path: bundleSeeder() });

    // Role assumed by every environment's runtime instance — SSM (for the
    // Lambdas' health/idle checks), read its environment's API-key secret,
    // and read the weights.
    const instanceRole = new iam.Role(this, 'InstanceRole', {
      assumedBy: new iam.ServicePrincipal('ec2.amazonaws.com'),
      managedPolicies: [
        iam.ManagedPolicy.fromAwsManagedPolicyName('AmazonSSMManagedInstanceCore'),
      ],
    });
    instanceRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['secretsmanager:GetSecretValue'],
        resources: [envSecretArn],
      }),
    );
    // Just what the CloudWatch agent needs to ship logs — create a stream and
    // put events into the three pre-created groups. No logs:CreateLogGroup:
    // the groups exist already, and scoping to these ARNs keeps the grant
    // narrower than the CloudWatchAgentServerPolicy managed policy would.
    instanceRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['logs:CreateLogStream', 'logs:PutLogEvents'],
        resources: [
          ...RUNNERS.map((runner) => engineLogGroups[runner].logGroupArn),
          bootLogGroup.logGroupArn,
        ],
      }),
    );
    // Broad over the whole models/ tree: the deploy-config chooses the prefix
    // (per runner + model + quant), so the grant can't be pinned to one.
    weightsBucket.grantRead(instanceRole, 'models/*');
    const instanceProfile = new iam.InstanceProfile(this, 'InstanceProfile', {
      role: instanceRole,
    });

    // Role for the disposable seed instance — write the weights it downloads
    // from Hugging Face, and read the HF token if the repo is gated.
    const seedRole = new iam.Role(this, 'SeedRole', {
      assumedBy: new iam.ServicePrincipal('ec2.amazonaws.com'),
      managedPolicies: [
        iam.ManagedPolicy.fromAwsManagedPolicyName('AmazonSSMManagedInstanceCore'),
      ],
    });
    weightsBucket.grantReadWrite(seedRole, 'models/*');
    hfSecret?.grantRead(seedRole);
    // Fetch the seeder bundle, and ship records into the seed group only.
    seederAsset.grantRead(seedRole);
    seedRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['logs:CreateLogStream', 'logs:PutLogEvents'],
        resources: [seedLogGroup.logGroupArn, `${seedLogGroup.logGroupArn}:*`],
      }),
    );
    const seedProfile = new iam.InstanceProfile(this, 'SeedProfile', { role: seedRole });

    /** Everything a Lambda needs to launch and supervise seeds. */
    const seedEnv = {
      WEIGHTS_BUCKET: weightsBucket.bucketName,
      SEED_INSTANCE_TYPE: cfg.seedInstanceType,
      SEED_SUBNET_ID: vpc.publicSubnets[0].subnetId,
      SEED_SECURITY_GROUP_ID: seedSg.securityGroupId,
      SEED_INSTANCE_PROFILE_ARN: seedProfile.instanceProfileArn,
      HF_TOKEN_SECRET_ARN: hfSecret?.secretArn ?? '',
      SEEDER_BUCKET: seederAsset.s3BucketName,
      SEEDER_KEY: seederAsset.s3ObjectKey,
      // The boot script renders this into `shutdown -h +N` and the sweep reads
      // the same value, so the two caps cannot drift apart.
      MAX_SEED_MINUTES: String(cfg.maxSeedMinutes),
    };

    /** Launching a seed instance: run it, tag it, and pass it the seed role. */
    const seedLaunchStatements = () => [
      new iam.PolicyStatement({ actions: ['ec2:RunInstances'], resources: ['*'] }),
      new iam.PolicyStatement({
        actions: ['ec2:CreateTags'],
        resources: [`arn:${cdk.Aws.PARTITION}:ec2:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:*/*`],
        conditions: { StringEquals: { 'ec2:CreateAction': 'RunInstances' } },
      }),
      // Only the seed role, and only to EC2, so this cannot be used to hand a
      // caller a more privileged role.
      new iam.PolicyStatement({
        actions: ['iam:PassRole'],
        resources: [seedRole.roleArn],
        conditions: { StringEquals: { 'iam:PassedToService': 'ec2.amazonaws.com' } },
      }),
      // The stock AL2023 image id lives in an AWS-owned public parameter.
      new iam.PolicyStatement({
        actions: ['ssm:GetParameter'],
        resources: [
          `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}::parameter/aws/service/ami-amazon-linux-latest/*`,
        ],
      }),
    ];

    /** Reading and writing seed records. */
    const seedLogStatements = () => [
      new iam.PolicyStatement({
        actions: [
          'logs:DescribeLogStreams',
          'logs:GetLogEvents',
          'logs:CreateLogStream',
          'logs:PutLogEvents',
        ],
        resources: [seedLogGroup.logGroupArn, `${seedLogGroup.logGroupArn}:*`],
      }),
    ];

    /** Terminating a seed — tag-scoped, so these credentials cannot reach an inference box. */
    const seedTerminateStatement = () =>
      new iam.PolicyStatement({
        actions: ['ec2:TerminateInstances'],
        resources: ['*'],
        conditions: { StringEquals: { [`ec2:ResourceTag/${TAG_KEY}`]: SEED_TAG_VALUE } },
      });

    const runShellScriptDocArn = `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}::document/AWS-RunShellScript`;

    const describeStatement = new iam.PolicyStatement({
      actions: ['ec2:DescribeInstances'],
      resources: ['*'],
    });
    // The boot-failure marker is the one SSM call left on the wake path: the
    // marker is a file on disk with no HTTP endpoint, so the start Lambda reads
    // it over SSM. Every other daemon call is a direct HTTP fetch. SendCommand
    // authorises the document AND the target instance as separate resources.
    // A tag condition can only hold on the instance — the AWS-managed
    // AWS-RunShellScript document is untagged, so putting both ARNs in one
    // conditioned statement denies the document and the whole call fails with
    // AccessDenied. Grant them in two statements: instance tag-scoped,
    // document open. GetCommandInvocation is unscoped (the same tolerance the
    // old describe statement gave it).
    const markerStatements = () => [
      new iam.PolicyStatement({
        actions: ['ssm:SendCommand'],
        resources: [`arn:${cdk.Aws.PARTITION}:ec2:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:instance/*`],
        conditions: { StringEquals: { [`ssm:resourceTag/${TAG_KEY}`]: TAG_VALUE } },
      }),
      new iam.PolicyStatement({
        actions: ['ssm:SendCommand'],
        resources: [runShellScriptDocArn],
      }),
      new iam.PolicyStatement({
        actions: ['ssm:GetCommandInvocation'],
        resources: ['*'],
      }),
    ];
    // The per-environment SSM state (the deploy-config) lives under
    // /cloud-vm-llm/<env>/ — created and read at runtime, not by CDK.
    const envParamsStatement = new iam.PolicyStatement({
      actions: ['ssm:GetParameter', 'ssm:PutParameter'],
      resources: [envParamArn],
    });

    // The idle sweep only reads the deploy-config: activity history lives on
    // the instance now, so nothing in the stop path writes a parameter.
    const readEnvParamsStatement = new iam.PolicyStatement({
      actions: ['ssm:GetParameter'],
      resources: [envParamArn],
    });

    const commonEnv = {
      CONTROL_PLANE_VERSION: cfg.controlPlaneVersion,
      TAG_KEY,
      TAG_VALUE,
      ENGINE_PORT: String(cfg.enginePort),
    };

    // Scheduler group for user-defined start/stop schedules (the schedule
    // Lambda below fills it in). Created here rather than beside the schedule
    // Lambda because the stop Lambda's undeploy must clear a node's
    // schedules too, and the start Lambda's one-shot retry must live in the
    // same group, so both take the group's name from the same construct.
    const scheduleGroup = new scheduler.CfnScheduleGroup(this, 'ScheduleGroup');
    const scheduleArnPattern = `arn:${cdk.Aws.PARTITION}:scheduler:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:schedule/${scheduleGroup.ref}/*`;

    // What a schedule runs as: invoke the start or stop Lambda, nothing else.
    // The start Lambda's one-shot retry schedule is a target of the same role.
    const schedulerRole = new iam.Role(this, 'SchedulerRole', {
      description: 'Assumed by EventBridge Scheduler to run scheduled starts, stops and start retries',
      assumedBy: new iam.ServicePrincipal('scheduler.amazonaws.com', {
        conditions: { StringEquals: { 'aws:SourceAccount': cdk.Aws.ACCOUNT_ID } },
      }),
    });

    const startFn = new nodejs.NodejsFunction(this, 'StartFn', {
      description: 'Launches an environment instance (or re-wakes a stopped one; per-AZ capacity fallback) and waits until it serves',
      entry: path.join(__dirname, '..', 'lambda', 'start', 'index.ts'),
      handler: 'handler',
      runtime: lambda.Runtime.NODEJS_22_X,
      architecture: lambda.Architecture.ARM_64,
      // VPC-attached to the private subnets, like the gateway — the Lambda
      // needs internet access for its AWS API calls, which a public subnet
      // would not give it. The private network is what reaches the daemon.
      vpc,
      vpcSubnets: { subnets: vpc.privateSubnets },
      securityGroups: [controlPlaneSg],
      // 15 min (Lambda max) so a cold wake — S3 sync + weight load — can return
      // "ready" in one call rather than making spinloop poll through a 503.
      timeout: cdk.Duration.seconds(900),
      memorySize: 256,
      logGroup: lambdaLogGroup('StartFnLogGroup', 'start'),
      environment: {
        ...commonEnv,
        // Seeding: the weights gate launches the seed itself when the
        // weights are not in S3 yet, the same path deploy takes, and reports
        // the seed id back so the caller can follow it.
        ...seedEnv,
        MAX_CONCURRENT_SEEDS: String(cfg.maxConcurrentSeeds),
        AMI_ROLE_TAG_KEY,
        AMI_ROLE_TAG_VALUE,
        AMI_RUNNER_TAG_KEY,
        INSTANCE_TYPE: cfg.instanceType,
        SUBNET_IDS: vpc.publicSubnets.map((s) => s.subnetId).join(','),
        INSTANCE_PROFILE_ARN: instanceProfile.instanceProfileArn,
        // Log groups the instance's CloudWatch agent ships to, one env var
        // per runner by convention (logGroupEnvVar). The group is fixed; the
        // stream (<env>/<instance-id>) is filled in at boot.
        ...Object.fromEntries(
          RUNNERS.map((runner) => [logGroupEnvVar(runner), engineLogGroups[runner].logGroupName]),
        ),
        BOOT_LOG_GROUP: bootLogGroup.logGroupName,
        // The environment's EIP, security group, API key and deploy-config are
        // all found at wake by the environment name — not baked into the env.
        // The one-shot retry schedule: the group it lives in and the role
        // Scheduler assumes. The start Lambda's own ARN is derived at runtime
        // from its own name — a function cannot name its own ARN in its own props.
        SCHEDULE_GROUP: scheduleGroup.ref,
        SCHEDULER_ROLE_ARN: schedulerRole.roleArn,
        AWS_ACCOUNT_ID: cdk.Aws.ACCOUNT_ID,
        AWS_PARTITION: cdk.Aws.PARTITION,
      },
    });
    // RunInstances resource-level scoping is impractical (it spans instance,
    // volume, network-interface, subnet, sg, image, profile), so it is granted
    // broadly; CreateTags is limited to the launch. Terminate (in the stop
    // Lambda) is tag-scoped, which bounds what these credentials can destroy.
    startFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:RunInstances', 'ec2:AssociateAddress'],
        resources: ['*'],
      }),
    );
    // Re-wake: start a stopped instance of this environment. Tag-scoped, like
    // the stop Lambda's actions.
    startFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:StartInstances'],
        resources: ['*'],
        conditions: { StringEquals: { [`ec2:ResourceTag/${TAG_KEY}`]: TAG_VALUE } },
      }),
    );
    startFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:CreateTags'],
        resources: [`arn:${cdk.Aws.PARTITION}:ec2:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:*/*`],
        conditions: { StringEquals: { 'ec2:CreateAction': 'RunInstances' } },
      }),
    );
    // Started-At: the session start written when a stopped instance is
    // re-woken — the max-runtime cap must measure the session, not first boot.
    startFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:CreateTags'],
        resources: [`arn:${cdk.Aws.PARTITION}:ec2:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:*/*`],
        conditions: { StringEquals: { [`ec2:ResourceTag/${TAG_KEY}`]: TAG_VALUE } },
      }),
    );
    startFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['iam:PassRole'],
        resources: [instanceRole.roleArn],
        conditions: { StringEquals: { 'iam:PassedToService': 'ec2.amazonaws.com' } },
      }),
    );
    startFn.addToRolePolicy(describeStatement);
    // The weights gate: launching the seed instance needs exactly the grants
    // the deploy and seed Lambdas have — run it, tag it, pass the seed role,
    // read the stock image id.
    seedLaunchStatements().forEach((s) => startFn.addToRolePolicy(s));
    // Read-only on the weights: only to check whether the manifest is there.
    weightsBucket.grantRead(startFn, 'models/*');
    markerStatements().forEach((s) => startFn.addToRolePolicy(s));
    // Find the latest baked AMI, the environment's EIP and its security group.
    // These Describe calls have no resource-level scoping.
    startFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:DescribeImages', 'ec2:DescribeAddresses', 'ec2:DescribeSecurityGroups'],
        resources: ['*'],
      }),
    );
    startFn.addToRolePolicy(envParamsStatement);
    // The per-environment start lock and start record are created with the
    // grants above and removed here; deleting is limited to those two
    // parameters so the start cannot delete an environment's deploy-config.
    startFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ssm:DeleteParameter'],
        resources: [
          `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:parameter/cloud-vm-llm/*/wake-lock`,
          `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:parameter/cloud-vm-llm/*/start-state`,
        ],
      }),
    );
    startFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['secretsmanager:GetSecretValue'],
        resources: [envSecretArn],
      }),
    );
    // The one-shot retry schedule: created and deleted by the start Lambda on
    // every retryable reply, so the start continues after the client that
    // began it is gone. The name is never the user-schedule prefix, so the
    // schedule mirror leaves it alone.
    startFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['scheduler:CreateSchedule', 'scheduler:UpdateSchedule', 'scheduler:DeleteSchedule'],
        resources: [scheduleArnPattern],
      }),
    );

    const stopFn = new nodejs.NodejsFunction(this, 'StopFn', {
      description:
        'Stops idle environment instances (scheduled sweep) and terminates them after stop retention - or stops/terminates/undeploys one immediately on request',
      entry: path.join(__dirname, '..', 'lambda', 'stop', 'index.ts'),
      handler: 'handler',
      runtime: lambda.Runtime.NODEJS_22_X,
      architecture: lambda.Architecture.ARM_64,
      // VPC-attached to the private subnets, like the start Lambda, so the
      // idle scrape and the daemon stop reach the instance over the VPC
      // network while the AWS API calls ride the NAT gateway.
      vpc,
      vpcSubnets: { subnets: vpc.privateSubnets },
      securityGroups: [controlPlaneSg],
      timeout: cdk.Duration.seconds(120),
      memorySize: 256,
      logGroup: lambdaLogGroup('StopFnLogGroup', 'stop'),
      environment: {
        ...commonEnv,
        IDLE_THRESHOLD_MINUTES: String(cfg.idleThresholdMinutes),
        STOP_RETENTION_MINUTES: String(cfg.stopRetentionMinutes),
        GRACE_PERIOD_MINUTES: String(cfg.gracePeriodMinutes),
        MAX_RUNTIME_MINUTES: String(cfg.maxRuntimeMinutes),
        // The sweep's seed pass, layer three of the termination guarantee.
        MAX_SEED_MINUTES: String(cfg.maxSeedMinutes),
        SEED_STALL_MINUTES: String(cfg.seedStallMinutes),
        // Undeploy clears the node's schedules from this group.
        SCHEDULE_GROUP: scheduleGroup.ref,
      },
    });
    stopFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:TerminateInstances', 'ec2:StopInstances'],
        resources: ['*'],
        conditions: { StringEquals: { [`ec2:ResourceTag/${TAG_KEY}`]: TAG_VALUE } },
      }),
    );
    // Stopped-At: the control plane's own stop time — EC2 has no equivalent.
    stopFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:CreateTags'],
        resources: [`arn:${cdk.Aws.PARTITION}:ec2:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:*/*`],
        conditions: { StringEquals: { [`ec2:ResourceTag/${TAG_KEY}`]: TAG_VALUE } },
      }),
    );
    stopFn.addToRolePolicy(describeStatement);
    stopFn.addToRolePolicy(readEnvParamsStatement);
    // The seed pass: reap stalled or over-age seeds and record why.
    stopFn.addToRolePolicy(seedTerminateStatement());
    seedLogStatements().forEach((s) => stopFn.addToRolePolicy(s));
    // Undeploy: find the node's EIP and security group by env tag
    // before releasing and deleting them (Describe calls have no resource-
    // level scoping). Terminate keeps its existing tag-scoped grant.
    stopFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:DescribeAddresses', 'ec2:DescribeSecurityGroups'],
        resources: ['*'],
      }),
    );
    // Release and delete: neither action evaluates ec2:ResourceTag conditions,
    // so the env-tag scoping is the Lambda's tag-filtered lookup above, and the
    // grant is pinned to the EC2 resource kinds — never `*`.
    stopFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:ReleaseAddress', 'ec2:DeleteSecurityGroup'],
        resources: [
          `arn:${cdk.Aws.PARTITION}:ec2:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:elastic-ip/*`,
          `arn:${cdk.Aws.PARTITION}:ec2:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:security-group/*`,
        ],
      }),
    );
    // Undeploy deletes exactly the parameter kinds that name a
    // node — it cannot remove another path or a stray parameter.
    stopFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ssm:DeleteParameter'],
        resources: [
          `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:parameter/cloud-vm-llm/*/deploy-config`,
          `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:parameter/cloud-vm-llm/*/schedules`,
          `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:parameter/cloud-vm-llm/*/wake-lock`,
          `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:parameter/cloud-vm-llm/*/start-state`,
        ],
      }),
    );
    // The stop records the action it is running — the same parameter the
    // start Lambda writes — and clears it when the stop returns.
    stopFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ssm:PutParameter'],
        resources: [
          `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:parameter/cloud-vm-llm/*/start-state`,
        ],
      }),
    );
    // The node's own secrets, under the shared cloud-vm-llm scope. Delete
    // alone is not enough: the undeploy asks the secret whether it exists
    // before deleting it, and a denied Describe would abort the teardown
    // after the instance is already gone. GetSecretValue is for the daemon
    // token the idle scrape reads at call time.
    stopFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['secretsmanager:DescribeSecret', 'secretsmanager:DeleteSecret', 'secretsmanager:GetSecretValue'],
        resources: [envSecretArn],
      }),
    );
    // Clear the node's schedules from the group — deletion only. The
    // stop Lambda cannot mint schedules; that stays the schedule Lambda's.
    stopFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['scheduler:DeleteSchedule'],
        resources: [scheduleArnPattern],
      }),
    );
    // ListSchedules has no resource-level scoping.
    stopFn.addToRolePolicy(
      new iam.PolicyStatement({ actions: ['scheduler:ListSchedules'], resources: ['*'] }),
    );

    // The control plane `spinloop cloud deploy` calls: it creates the named
    // environment's resources (EIP, security group, API key, SSM state) if
    // absent, seeds the weights if missing, and writes the environment's
    // deploy-config. spinloop needs only Lambda invoke (SigV4), no SSM/EC2 perms
    // of its own.
    const deployFn = new nodejs.NodejsFunction(this, 'DeployFn', {
      description: 'Creates an environment (EIP/SG/key/state) and sets what it serves',
      entry: path.join(__dirname, '..', 'lambda', 'deploy', 'index.ts'),
      handler: 'handler',
      runtime: lambda.Runtime.NODEJS_22_X,
      architecture: lambda.Architecture.ARM_64,
      timeout: cdk.Duration.seconds(60),
      memorySize: 256,
      logGroup: lambdaLogGroup('DeployFnLogGroup', 'deploy'),
      environment: {
        CONTROL_PLANE_VERSION: cfg.controlPlaneVersion,
        ENGINE_PORT: String(cfg.enginePort),
        VPC_ID: vpc.vpcId,
        // Seeding: the Lambda launches the disposable download instance itself
        // when the posted config names weights that are not in S3 yet, and
        // returns the seed id so the caller can follow it.
        ...seedEnv,
      },
    });
    deployFn.addToRolePolicy(envParamsStatement);
    // Read-only on the weights: the Lambda only checks whether the sentinel
    // object exists; the seed instance itself does the writing.
    weightsBucket.grantRead(deployFn, 'models/*');
    // Environment creation: allocate the EIP, create the security group and
    // reconcile its ingress, tag both at creation. Describe* are unscoped.
    deployFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: [
          'ec2:DescribeImages',
          'ec2:DescribeInstances',
          'ec2:DescribeAddresses',
          'ec2:DescribeSecurityGroups',
          'ec2:AllocateAddress',
          'ec2:CreateSecurityGroup',
          'ec2:AuthorizeSecurityGroupIngress',
          'ec2:RevokeSecurityGroupIngress',
        ],
        resources: ['*'],
      }),
    );
    // AllocateAddress and CreateSecurityGroup both tag inline via
    // TagSpecifications, which needs ec2:CreateTags as its own grant — the
    // resource-creation action alone does not cover it.
    deployFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:CreateTags'],
        resources: [`arn:${cdk.Aws.PARTITION}:ec2:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:*/*`],
        conditions: {
          StringEquals: { 'ec2:CreateAction': ['AllocateAddress', 'CreateSecurityGroup'] },
        },
      }),
    );
    seedLaunchStatements().forEach((s) => deployFn.addToRolePolicy(s));
    // CreateSecret/DescribeSecret mint the environment's key on first deploy;
    // PutSecretValue rotates it when a deploy supplies a key, which
    // invalidates the old value. All scoped to the per-environment secrets.
    deployFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: [
          'secretsmanager:CreateSecret',
          'secretsmanager:DescribeSecret',
          'secretsmanager:PutSecretValue',
        ],
        resources: [envSecretArn],
      }),
    );

    // The seed control surface: start, status, list and stop. Separate from
    // DeployFn because a progress poll should not re-enter a function whose job
    // is to mutate environment state, and because seeds are account-wide —
    // nothing here takes an environment.
    const seedFn = new nodejs.NodejsFunction(this, 'SeedFn', {
      description: 'Starts, reports on, lists and stops model weight seeds',
      entry: path.join(__dirname, '..', 'lambda', 'seed', 'index.ts'),
      handler: 'handler',
      runtime: lambda.Runtime.NODEJS_22_X,
      architecture: lambda.Architecture.ARM_64,
      timeout: cdk.Duration.seconds(60),
      memorySize: 256,
      logGroup: lambdaLogGroup('SeedFnLogGroup', 'seed'),
      environment: {
        CONTROL_PLANE_VERSION: cfg.controlPlaneVersion,
        TAG_KEY,
        ...seedEnv,
        MAX_CONCURRENT_SEEDS: String(cfg.maxConcurrentSeeds),
      },
    });
    seedLaunchStatements().forEach((s) => seedFn.addToRolePolicy(s));
    seedLogStatements().forEach((s) => seedFn.addToRolePolicy(s));
    seedFn.addToRolePolicy(seedTerminateStatement());
    seedFn.addToRolePolicy(
      new iam.PolicyStatement({ actions: ['ec2:DescribeInstances'], resources: ['*'] }),
    );
    // Read-only on the weights: only to check whether the manifest is there.
    weightsBucket.grantRead(seedFn, 'models/*');

    const statsFn = new nodejs.NodejsFunction(this, 'StatsFn', {
      description: 'Returns instance metrics: token usage, GPU, CPU, RAM',
      entry: path.join(__dirname, '..', 'lambda', 'stats', 'index.ts'),
      handler: 'handler',
      runtime: lambda.Runtime.NODEJS_22_X,
      architecture: lambda.Architecture.ARM_64,
      // VPC-attached to the private subnets, like the start Lambda, so the
      // metrics scrape and the version read reach the daemon over the VPC
      // network.
      vpc,
      vpcSubnets: { subnets: vpc.privateSubnets },
      securityGroups: [controlPlaneSg],
      timeout: cdk.Duration.seconds(90),
      memorySize: 256,
      logGroup: lambdaLogGroup('StatsFnLogGroup', 'stats'),
      environment: {
        ...commonEnv,
      },
    });
    statsFn.addToRolePolicy(describeStatement);
    // Read-only on the deploy-config: inventory lists the plane's nodes, and
    // the per-node branch reads one — neither writes state.
    statsFn.addToRolePolicy(readEnvParamsStatement);
    // Read the environment's secrets — the daemon token (and, where the
    // reply carries one, the API key) — to authenticate the direct calls.
    statsFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['secretsmanager:GetSecretValue'],
        resources: [envSecretArn],
      }),
    );
    // Inventory (GET without ?env=): enumerate the plane's nodes by
    // listing the deploy-config parameters under its own path, and read the
    // env tag off Elastic IPs and security groups. DescribeInstances rides
    // the describe grant above; Describe calls have no resource-level scoping.
    statsFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ssm:GetParametersByPath'],
        resources: [
          `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:parameter/cloud-vm-llm/*`,
        ],
      }),
    );
    statsFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:DescribeAddresses', 'ec2:DescribeSecurityGroups'],
        resources: ['*'],
      }),
    );

    const startUrl = startFn.addFunctionUrl({ authType: lambda.FunctionUrlAuthType.AWS_IAM });
    const stopUrl = stopFn.addFunctionUrl({ authType: lambda.FunctionUrlAuthType.AWS_IAM });
    const deployUrl = deployFn.addFunctionUrl({ authType: lambda.FunctionUrlAuthType.AWS_IAM });
    const statsUrl = statsFn.addFunctionUrl({ authType: lambda.FunctionUrlAuthType.AWS_IAM });
    const seedUrl = seedFn.addFunctionUrl({ authType: lambda.FunctionUrlAuthType.AWS_IAM });

    // Env Lambda — returns the API key and base URL for a running endpoint,
    // plus what is deployed to it (from the deploy-config), when there is one.
    // Minimal perms: read the environment's EIP, API key and deploy-config;
    // no EC2 write.
    const envFn = new nodejs.NodejsFunction(this, 'EnvFn', {
      description: 'Returns base URL, API key and deploy-config for a running environment instance',
      entry: path.join(__dirname, '..', 'lambda', 'env', 'index.ts'),
      handler: 'handler',
      runtime: lambda.Runtime.NODEJS_22_X,
      architecture: lambda.Architecture.ARM_64,
      timeout: cdk.Duration.seconds(30),
      memorySize: 128,
      logGroup: lambdaLogGroup('EnvFnLogGroup', 'env'),
      environment: {
        CONTROL_PLANE_VERSION: cfg.controlPlaneVersion,
        TAG_KEY,
        TAG_VALUE,
        ENGINE_PORT: String(cfg.enginePort),
      },
    });
    // Read the environment's EIP and API key.
    envFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:DescribeAddresses', 'ec2:DescribeInstances'],
        resources: ['*'],
      }),
    );
    envFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['secretsmanager:GetSecretValue'],
        resources: [envSecretArn],
      }),
    );
    // Read-only: env never writes the deploy-config, only start/deploy/stats do.
    envFn.addToRolePolicy(readEnvParamsStatement);

    const envUrl = envFn.addFunctionUrl({ authType: lambda.FunctionUrlAuthType.AWS_IAM });

    // Update Lambda — handles arbitrary post-provision instance commands
    // (currently: set-keep). The first command sets the Retain-Until tag.
    const updateFn = new nodejs.NodejsFunction(this, 'UpdateFn', {
      description: 'Arbitrary instance commands — currently: set-keep (retain instance)',
      entry: path.join(__dirname, '..', 'lambda', 'update', 'index.ts'),
      handler: 'handler',
      runtime: lambda.Runtime.NODEJS_22_X,
      architecture: lambda.Architecture.ARM_64,
      timeout: cdk.Duration.seconds(30),
      memorySize: 128,
      logGroup: lambdaLogGroup('UpdateFnLogGroup', 'update'),
      environment: {
        CONTROL_PLANE_VERSION: cfg.controlPlaneVersion,
        TAG_KEY,
        TAG_VALUE,
      },
    });
    // Describe to find the instance by tag; CreateTags to apply the Retain-Until tag.
    // ec2:CreateTags does not support resource tag conditions, so it is broad.
    updateFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ec2:DescribeInstances', 'ec2:CreateTags'],
        resources: ['*'],
      }),
    );

    const updateUrl = updateFn.addFunctionUrl({ authType: lambda.FunctionUrlAuthType.AWS_IAM });

    // Schedules — cron-driven start and stop per environment. The schedule
    // Lambda keeps each environment's list in SSM and mirrors it into
    // EventBridge Scheduler schedules in this group (the group itself, and
    // its ARN pattern, are created above with the start Lambda); Scheduler
    // (not a classic rule) because it takes an IANA time zone and follows
    // daylight saving.
    startFn.grantInvoke(schedulerRole);
    stopFn.grantInvoke(schedulerRole);

    const scheduleFn = new nodejs.NodejsFunction(this, 'ScheduleFn', {
      description: 'Sets, reads and clears an environment\'s cron start/stop schedules',
      entry: path.join(__dirname, '..', 'lambda', 'schedule', 'index.ts'),
      handler: 'handler',
      runtime: lambda.Runtime.NODEJS_22_X,
      architecture: lambda.Architecture.ARM_64,
      timeout: cdk.Duration.seconds(60),
      memorySize: 256,
      logGroup: lambdaLogGroup('ScheduleFnLogGroup', 'schedule'),
      environment: {
        CONTROL_PLANE_VERSION: cfg.controlPlaneVersion,
        SCHEDULE_GROUP: scheduleGroup.ref,
        SCHEDULER_ROLE_ARN: schedulerRole.roleArn,
        START_FN_ARN: startFn.functionArn,
        STOP_FN_ARN: stopFn.functionArn,
      },
    });
    scheduleFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['ssm:GetParameter', 'ssm:PutParameter', 'ssm:DeleteParameter'],
        // Its own parameter only: it does not read the deploy-config or touch
        // the start lock.
        resources: [
          `arn:${cdk.Aws.PARTITION}:ssm:${cdk.Aws.REGION}:${cdk.Aws.ACCOUNT_ID}:parameter/cloud-vm-llm/*/schedules`,
        ],
      }),
    );
    scheduleFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['scheduler:CreateSchedule', 'scheduler:UpdateSchedule', 'scheduler:DeleteSchedule'],
        resources: [scheduleArnPattern],
      }),
    );
    // ListSchedules has no resource-level scoping.
    scheduleFn.addToRolePolicy(
      new iam.PolicyStatement({ actions: ['scheduler:ListSchedules'], resources: ['*'] }),
    );
    scheduleFn.addToRolePolicy(
      new iam.PolicyStatement({
        actions: ['iam:PassRole'],
        resources: [schedulerRole.roleArn],
        conditions: { StringEquals: { 'iam:PassedToService': 'scheduler.amazonaws.com' } },
      }),
    );

    const scheduleUrl = scheduleFn.addFunctionUrl({ authType: lambda.FunctionUrlAuthType.AWS_IAM });

    // The human-facing principal behind the CLI's long-lived credential:
    // `spinloop cloud auth --store` creates an access key for this user and
    // keeps it in the operator's OS keystore, so day-to-day control calls
    // work between SSO log-ins. The policy is day-to-day control only —
    // invoke the control URLs, read the instance logs, discover the stack,
    // price an instance, and manage this user's own access keys; bootstrap,
    // bake, and provisioning stay with the administrator's credentials.
    const remoteCliUserName = 'cloud-vm-llm-remote-cli';
    const remoteCliUser = new iam.User(this, 'RemoteCliUser', { userName: remoteCliUserName });
    // The grant is a customer managed policy, not an inline one: IAM caps the
    // aggregate size of a user's inline policies at 2,048 characters, and the
    // seven control functions plus their log groups do not fit in it (the
    // managed-policy limit is 6,144). The invoke-url grant takes the form
    // grantInvokeUrl renders — the two actions, the auth-type conditions, the
    // backing functions' ARNs — merged into one statement per action.
    const controlFunctionArns = [startUrl, stopUrl, deployUrl, statsUrl, seedUrl, envUrl, updateUrl, scheduleUrl].map(
      (url) => url.functionArn,
    );
    const controlLogGroupArns = [
      ...RUNNERS.map((runner) => engineLogGroups[runner].logGroupArn),
      bootLogGroup.logGroupArn,
    ];
    const remoteCliPolicy = new iam.ManagedPolicy(this, 'RemoteCliPolicy', {
      statements: [
        new iam.PolicyStatement({
          actions: ['lambda:InvokeFunctionUrl'],
          resources: controlFunctionArns,
          conditions: { StringEquals: { 'lambda:FunctionUrlAuthType': 'AWS_IAM' } },
        }),
        new iam.PolicyStatement({
          actions: ['lambda:InvokeFunction'],
          resources: controlFunctionArns,
          conditions: { Bool: { 'lambda:InvokedViaFunctionUrl': true } },
        }),
        // GetLogEvents and DescribeLogStreams address the streams, so the
        // grant covers the groups and their streams.
        new iam.PolicyStatement({
          actions: ['logs:DescribeLogStreams', 'logs:FilterLogEvents', 'logs:GetLogEvents'],
          resources: [...controlLogGroupArns, ...controlLogGroupArns.map((arn) => `${arn}:*`)],
        }),
        // AWS::StackId resolves to this stack's ARN.
        new iam.PolicyStatement({
          actions: ['cloudformation:DescribeStacks'],
          resources: [cdk.Fn.ref('AWS::StackId')],
        }),
        // The Price List API has no resource-level scoping.
        new iam.PolicyStatement({ actions: ['pricing:GetProducts'], resources: ['*'] }),
        // Self-service rotation: the stored key manages this user's own access
        // keys, so `--store` can run with the stored key alone. The ARN is
        // built from pseudo parameters rather than the user's attribute: the
        // policy attaches to the user, so referencing the user would be a
        // dependency cycle.
        new iam.PolicyStatement({
          actions: ['iam:GetUser', 'iam:ListAccessKeys', 'iam:CreateAccessKey', 'iam:DeleteAccessKey'],
          resources: [
            cdk.Fn.join('', [
              'arn:',
              cdk.Aws.PARTITION,
              ':iam::',
              cdk.Aws.ACCOUNT_ID,
              `:user/${remoteCliUserName}`,
            ]),
          ],
        }),
      ],
    });
    remoteCliUser.addManagedPolicy(remoteCliPolicy);

    new events.Rule(this, 'IdleCheckRule', {
      description: 'Periodic idle sweep across every environment instance',
      schedule: events.Schedule.rate(cdk.Duration.minutes(5)),
      targets: [new targets.LambdaFunction(stopFn)],
    });

    // Discovery: `spinloop cloud deploy` reads these stack outputs (by the
    // well-known stack name) to find the control plane from any machine with
    // account access — no local file carries them.
    // Consumed by the gateway stack to grant the gateway function the invoke
    // and describe permissions it needs. Additive to the discovery outputs.
    new cdk.CfnOutput(this, 'StartFnArn', {
      value: startFn.functionArn,
      exportName: 'cloud-vm-llm:StartFnArn',
    });
    new cdk.CfnOutput(this, 'StatsFnArn', {
      value: statsFn.functionArn,
      exportName: 'cloud-vm-llm:StatsFnArn',
    });
    new cdk.CfnOutput(this, 'EnvFnArn', {
      value: envFn.functionArn,
      exportName: 'cloud-vm-llm:EnvFnArn',
    });
    new cdk.CfnOutput(this, 'StackArn', {
      value: cdk.Stack.of(this).stackId,
      exportName: 'cloud-vm-llm:StackArn',
    });
    new cdk.CfnOutput(this, 'StartUrl', { value: startUrl.url });
    new cdk.CfnOutput(this, 'StopUrl', { value: stopUrl.url });
    new cdk.CfnOutput(this, 'DeployUrl', { value: deployUrl.url });
    new cdk.CfnOutput(this, 'StatsUrl', { value: statsUrl.url });
    new cdk.CfnOutput(this, 'EnvUrl', { value: envUrl.url });
    new cdk.CfnOutput(this, 'SeedUrl', { value: seedUrl.url });
    new cdk.CfnOutput(this, 'UpdateUrl', { value: updateUrl.url });
    new cdk.CfnOutput(this, 'ScheduleUrl', { value: scheduleUrl.url });
    new cdk.CfnOutput(this, 'Region', { value: this.region });
    new cdk.CfnOutput(this, 'WeightsBucket', { value: weightsBucket.bucketName });
    new cdk.CfnOutput(this, 'VpcId', { value: vpc.vpcId });
    // The private subnet ids and their availability zones, comma-separated and
    // in the same order — consumed by the gateway stack, which runs the
    // gateway Lambda in them. The start, stop and stats Lambdas run in the
    // same subnets (see above).
    new cdk.CfnOutput(this, 'PrivateSubnetIds', { value: vpc.privateSubnets.map((s) => s.subnetId).join(',') });
    new cdk.CfnOutput(this, 'PrivateSubnetAZs', { value: vpc.privateSubnets.map((s) => s.availabilityZone).join(',') });
    // Consumed by the deploy Lambda (via SEED_* env vars) to launch the
    // disposable seed instance.
    new cdk.CfnOutput(this, 'SeedInstanceProfileArn', { value: seedProfile.instanceProfileArn });
    new cdk.CfnOutput(this, 'SeedInstanceType', { value: cfg.seedInstanceType });
    new cdk.CfnOutput(this, 'SeedSubnetId', { value: vpc.publicSubnets[0].subnetId });
    new cdk.CfnOutput(this, 'SeedSecurityGroupId', { value: seedSg.securityGroupId });
    new cdk.CfnOutput(this, 'HfTokenSecretArn', { value: hfSecret?.secretArn ?? '' });
    // The control URLs shared by every environment. No base_url here: an
    // environment's address is its own EIP, allocated at `spinloop cloud
    // deploy` and returned by it.
    new cdk.CfnOutput(this, 'SpinloopRemoteConfig', {
      value: `{"start_url":"${startUrl.url}","stop_url":"${stopUrl.url}","deploy_url":"${deployUrl.url}","stats_url":"${statsUrl.url}","env_url":"${envUrl.url}","seed_url":"${seedUrl.url}","update_url":"${updateUrl.url}","schedule_url":"${scheduleUrl.url}","region":"${this.region}"}`,
    });
  }
}
