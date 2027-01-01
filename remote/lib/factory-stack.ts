import * as cdk from 'aws-cdk-lib';
import {
  aws_dynamodb as dynamodb,
  aws_ec2 as ec2,
  aws_ecr as ecr,
  aws_ecr_assets as ecrAssets,
  aws_ecs as ecs,
  aws_iam as iam,
  aws_lambda as lambda,
  aws_logs as logs,
  aws_pipes as pipes,
  aws_s3 as s3,
  aws_sqs as sqs,
} from 'aws-cdk-lib';
import { Construct } from 'constructs';
import { type LlmConfig } from './config';

export interface FactoryStackProps extends cdk.StackProps {
  config: LlmConfig;
  /** Hosted dispatch backend. The default preserves the existing Fargate path. */
  dispatch?: 'fargate' | 'agentcore';
  /**
   * Path to the staged factory API ZIP. The ZIP contains the custom-runtime
   * binary and the sanitized factory configuration. Required except when
   * `destroyMode` is set.
   */
  assetPath?: string;
  /** ARN of the Secrets Manager object holding the factory API bearer token. */
  apiTokenSecretArn?: string;
  /** ARN of the Secrets Manager object holding the supervisor environment JSON. Required for Fargate. */
  runtimeEnvironmentSecretArn?: string;
  /** Optional AgentCore Runtime V2 ARN. Omit during bootstrap before runtime deployment. */
  runtimeArn?: string;
  /** Optional AgentCore Runtime V2 endpoint qualifier/target. */
  runtimeQualifier?: string;
  /** Optional recorded runtime region and target metadata. */
  runtimeRegion?: string;
  runtimeTarget?: string;
  /** Non-secret factory API credential reference used by the AgentCore dispatcher. */
  factoryApiSecretArn?: string;
  /** Non-secret factory API endpoint metadata for the AgentCore dispatcher. */
  factoryApiUrl?: string;
  /**
   * The supervisor image, either a registry URI or a CDK container image.
   * Use `supervisorAssetPath` when the image should be built from a Dockerfile.
   */
  supervisorImage?: string | ecs.ContainerImage;
  /** A Docker build context containing the supervisor Dockerfile. */
  supervisorAssetPath?: string;
  /** The durable state table. Defaults to a stable name for retained-state redeploys. */
  tableName?: string;
  /** Import a compatible existing table instead of creating a new one. */
  tableExisting?: boolean;
  /** Stream ARN read from the existing table during CLI preflight. */
  tableStreamArn?: string;
  /** The durable log bucket. A generated name is used when none is supplied. */
  logBucketName?: string;
  /** Import the retained log bucket instead of creating a new one. */
  logBucketExisting?: boolean;
  /** The DynamoDB namespace shared by the API and supervisors. */
  namespace?: string;
  /** The prefix of kept logs in the log bucket. */
  logPrefix?: string;
  /** The factory gateway URL required by hosted supervisors. */
  gatewayUrl?: string;
  /** The S3 workspace bucket required by the API and Fargate supervisors. */
  workspaceBucket?: string;
  /** The prefix of workspace snapshots in that bucket. */
  workspacePrefix?: string;
  /**
   * An existing control-plane VPC. When omitted, a small VPC with private,
   * NAT-routed subnets is created for Fargate; tasks never receive public IPs.
   * Private subnet settings require `vpcId`.
   */
  vpcId?: string;
  /** Comma-separated private subnet ids in `vpcId`, in AZ order. */
  privateSubnetIds?: string;
  /** Comma-separated availability zones corresponding to `privateSubnetIds`. */
  privateSubnetAZs?: string;
  /**
   * Destroy-only synthesis: return an empty stack so `cdk destroy` can find it
   * without an API asset, supervisor image, token, VPC, or other deploy input.
   */
  destroyMode?: boolean;
}

const DEFAULT_TABLE_NAME = 'cloud-vm-llm-factory-state';
const DEFAULT_CLUSTER_NAME = 'cloud-vm-llm-factory';
const DEFAULT_TASK_FAMILY = 'cloud-vm-llm-factory-supervisor';
const DEFAULT_PIPE_NAME = 'cloud-vm-llm-factory-dispatch';
const DEFAULT_OUTBOX_KEY_PREFIX = 'outbox#';
// DynamoDB Streams retains records for approximately 24 hours. Expire pipe
// records before that boundary so a failed dispatch reaches the DLQ while the
// source record is still available for diagnosis.
const PIPE_MAXIMUM_RECORD_AGE_SECONDS = 6 * 60 * 60;

// Grant data-plane access explicitly rather than using grantReadWriteData:
// that convenience grant also adds principal-only stream reads on this CDK
// version, which are not needed by either the API or a supervisor.
// DynamoDB authorizes each transaction item using its underlying item action;
// there is no separate dynamodb:TransactWriteItems IAM action.
const FACTORY_API_TABLE_ACTIONS = [
  'dynamodb:GetItem',
  'dynamodb:Query',
  'dynamodb:PutItem',
  'dynamodb:DeleteItem',
  'dynamodb:ConditionCheckItem',
];
const FACTORY_SUPERVISOR_TABLE_ACTIONS = [
  'dynamodb:GetItem',
  'dynamodb:Query',
  'dynamodb:PutItem',
  'dynamodb:DeleteItem',
  'dynamodb:ConditionCheckItem',
];
const FACTORY_DISPATCHER_TABLE_ACTIONS = [
  'dynamodb:GetItem',
  'dynamodb:Query',
  'dynamodb:PutItem',
  'dynamodb:DeleteItem',
  'dynamodb:ConditionCheckItem',
];

function grantFactoryTable(
  role: iam.Role,
  table: dynamodb.ITable,
  actions: string[],
  namespace: string,
): void {
  role.addToPolicy(
    new iam.PolicyStatement({
      actions,
      resources: [table.tableArn],
      conditions: {
        'ForAllValues:StringEquals': { 'dynamodb:LeadingKeys': namespace },
        Null: { 'dynamodb:LeadingKeys': 'false' },
      },
    }),
  );
}

function exactFactoryArn(value: string, label: string): RegExpMatchArray {
  if (!value || /[*?]/.test(value)) {
    throw new Error(`${label} must be exact`);
  }
  const match = value.match(
    /^arn:(aws|aws-cn|aws-us-gov):([a-z0-9-]+):([a-z0-9-]+):(\d{12}):(.+)$/,
  );
  if (!match) {
    throw new Error(`${label} must be an exact ARN`);
  }
  return match;
}

function exactFactorySecretArn(value: string, label: string, runtimeOwned = false): void {
  const match = exactFactoryArn(value, label);
  if (match[2] !== 'secretsmanager' || !match[5].startsWith('secret:')) {
    throw new Error(`${label} must be a Secrets Manager ARN`);
  }
  if (
    runtimeOwned &&
    !/^secret:spinloop\/runtime\/[A-Za-z][A-Za-z0-9_]{0,47}\/factory-api-[A-Za-z0-9]+$/.test(
      match[5],
    )
  ) {
    throw new Error(`${label} must name the runtime factory API secret`);
  }
}

function exactFactoryRuntimeArn(value: string): void {
  const match = exactFactoryArn(value, 'the AgentCore runtime ARN');
  if (
    match[2] !== 'bedrock-agentcore' ||
    !/^(runtime|agent)\/[A-Za-z0-9][A-Za-z0-9_-]*$/.test(match[5])
  ) {
    throw new Error('the AgentCore runtime ARN must name a base Runtime V2 resource');
  }
}

function factoryIAMPrefix(prefix: string, label: string): string {
  const normalized = prefix.replace(/\/+$/, '');
  if (/[*?]/.test(normalized)) {
    throw new Error(`${label} must not contain IAM wildcard characters`);
  }
  return normalized;
}

function grantFactoryLaunchReadOnly(
  role: iam.Role,
  bucket: s3.IBucket,
  prefix: string,
): void {
  const normalized = factoryIAMPrefix(prefix, 'the factory launch prefix');
  const resource = bucket.arnForObjects(`${normalized}/launches/*`);
  role.addToPolicy(
    new iam.PolicyStatement({
      actions: ['s3:GetObject'],
      resources: [resource],
    }),
  );
  // The broad log grant also covers this prefix. An explicit deny is
  // required because IAM allows are additive; otherwise the supervisor could
  // replace or delete the durable command document it is meant only to read.
  role.addToPolicy(
    new iam.PolicyStatement({
      effect: iam.Effect.DENY,
      actions: ['s3:PutObject', 's3:DeleteObject'],
      resources: [resource],
    }),
  );
}

function grantFactoryLogs(role: iam.Role, bucket: s3.IBucket, prefix: string): void {
  const normalized = factoryIAMPrefix(prefix, 'the factory log prefix');
  role.addToPolicy(
    new iam.PolicyStatement({
      actions: ['s3:GetObject', 's3:PutObject', 's3:DeleteObject'],
      resources: [bucket.arnForObjects(`${normalized}/*`)],
    }),
  );
  role.addToPolicy(
    new iam.PolicyStatement({
      actions: ['s3:ListBucket'],
      resources: [bucket.bucketArn],
      conditions: {
        StringLike: { 's3:prefix': [`${normalized}/`, `${normalized}/*`] },
      },
    }),
  );
  grantFactoryLaunchReadOnly(role, bucket, normalized);
}

function grantFactoryApiStagingRead(role: iam.Role, bucket: s3.IBucket, prefix: string): void {
  const normalized = factoryIAMPrefix(prefix, 'the factory workspace prefix');
  role.addToPolicy(
    new iam.PolicyStatement({
      // HeadObject is authorized by s3:GetObject. Completion only verifies the
      // immutable attempt/claim snapshot; it needs no canonical per-item
      // snapshot writes.
      actions: ['s3:GetObject'],
      resources: [bucket.arnForObjects(`${normalized}/staging/*/*/*.tar.gz`)],
    }),
  );
}

function grantFactoryWorkspace(role: iam.Role, bucket: s3.IBucket, prefix: string): void {
  const normalized = factoryIAMPrefix(prefix, 'the factory workspace prefix');
  role.addToPolicy(
    new iam.PolicyStatement({
      actions: ['s3:GetObject', 's3:PutObject'],
      resources: [bucket.arnForObjects(`${normalized}/items/*`)],
    }),
  );
  // Foreground shell launch documents are read by the supervisor. They live
  // beside item snapshots and need an explicit read-only grant and deny.
  grantFactoryLaunchReadOnly(role, bucket, normalized);
  role.addToPolicy(
    new iam.PolicyStatement({
      // VerifyAccess probes this exact key with HeadObject and PutObject;
      // item snapshots live under items/* and cannot grant these permissions.
      actions: ['s3:GetObject', 's3:PutObject', 's3:DeleteObject'],
      resources: [bucket.arnForObjects(`${normalized}/.access-probe`)],
    }),
  );
  // VerifyAccess tolerates a forbidden HeadBucket. The object probes need no
  // bucket-wide ListBucket grant, so do not allow enumeration of other prefixes.
}

function grantFactoryLaunchReads(role: iam.Role, bucket: s3.IBucket, prefix: string): void {
  const normalized = factoryIAMPrefix(prefix, 'the factory workspace prefix');
  role.addToPolicy(
    new iam.PolicyStatement({
      // Foreground launches stage large documents here. The supervisor only
      // reads the exact attempt launch object; the host upload uses the
      // operator's own scoped S3 identity, not this task role.
      actions: ['s3:GetObject'],
      resources: [bucket.arnForObjects(`${normalized}/attempts/*/launch.json`)],
    }),
  );
  // Object-level GetObject needs no ListBucket permission. In particular, do
  // not grant enumeration of the workspace bucket or its items prefix.
}

function grantFactoryContextBundleWrites(role: iam.Role, bucket: s3.IBucket, prefix: string): void {
  const normalized = factoryIAMPrefix(prefix, 'the factory workspace prefix');
  role.addToPolicy(
    new iam.PolicyStatement({
      // The dispatcher creates one immutable bundle per attempt. It does not
      // probe, enumerate, read or delete workspace objects.
      actions: ['s3:PutObject'],
      resources: [bucket.arnForObjects(`${normalized}/attempts/*/context.tar.gz`)],
    }),
  );
}

function list(value: string | undefined): string[] {
  return (value ?? '')
    .split(',')
    .map((item) => item.trim())
    .filter(Boolean);
}

// Return the repository name for a private ECR image URI. Other registries,
// including public ECR, do not need an ECR execution-role grant.
function privateEcrRepositoryName(image: string): string | undefined {
  const match = image.match(
    /^\d+\.dkr\.ecr(?:-fips)?\.[a-z0-9-]+\.amazonaws\.com(?:\.cn)?\/(.+)$/,
  );
  const imagePath = match?.[1];
  if (!imagePath) {
    return undefined;
  }
  const withoutDigest = imagePath.split('@')[0] ?? '';
  const repositoryName = withoutDigest.replace(/:[^:/]+$/, '');
  return repositoryName || undefined;
}

/**
 * The hosted factory: a stateless custom-runtime API, durable DynamoDB/S3
 * state, and one-shot Fargate supervisors started by a DynamoDB-stream pipe.
 * The table and log bucket are retained on destroy; compute and the Function
 * URL are not. The outbox rows share the table's `ns`/`k` keyspace and are the
 * only stream records admitted by the pipe filter.
 */
export class FactoryStack extends cdk.Stack {
  constructor(scope: Construct, id: string, props: FactoryStackProps) {
    super(scope, id, props);

    // In particular, do not resolve assets, import a VPC, or validate deploy
    // context here: destroy deletes the stack by name and never deploys it.
    if (props.destroyMode) {
      return;
    }

    if (!props.config) {
      throw new Error('the factory stack needs its LLM configuration');
    }
    const assetPath = props.assetPath ?? '';
    if (!assetPath) {
      throw new Error(
        'the factory stack needs the staged API ZIP — pass -c factoryAsset=<path-to-zip>',
      );
    }
    const apiTokenSecretArn = props.apiTokenSecretArn ?? '';
    if (!apiTokenSecretArn) {
      throw new Error(
        'the factory stack needs the API token secret ARN — pass -c factoryApiTokenSecretArn=<arn>',
      );
    }
    const dispatch = props.dispatch ?? 'fargate';
    if (dispatch !== 'fargate' && dispatch !== 'agentcore') {
      throw new Error('the factory stack dispatch must be fargate or agentcore');
    }
    const agentCore = dispatch === 'agentcore';
    const runtimeEnvironmentSecretArn = props.runtimeEnvironmentSecretArn ?? '';
    if (!agentCore && !runtimeEnvironmentSecretArn) {
      throw new Error(
        'the factory stack needs the supervisor environment secret ARN — pass -c factoryRuntimeEnvironmentSecretArn=<arn>',
      );
    }
    // Runtime metadata is optional during bootstrap. In particular, do not
    // turn a missing ARN into an account-wide AgentCore invoke permission.
    const runtimeArn = props.runtimeArn ?? '';
    const runtimeQualifier = props.runtimeQualifier ?? '';
    const runtimeRegion = props.runtimeRegion ?? '';
    const runtimeTarget = props.runtimeTarget ?? '';
    const factoryApiSecretArn = props.factoryApiSecretArn ?? '';
    const factoryApiUrl = props.factoryApiUrl ?? '';

    exactFactorySecretArn(apiTokenSecretArn, 'the factory API token secret ARN');
    if (runtimeEnvironmentSecretArn) {
      exactFactorySecretArn(runtimeEnvironmentSecretArn, 'the supervisor environment secret ARN');
    }
    if (factoryApiSecretArn) {
      exactFactorySecretArn(factoryApiSecretArn, 'the AgentCore factory API secret ARN', true);
    }
    if (runtimeArn) {
      exactFactoryRuntimeArn(runtimeArn);
    }
    const runtimeEndpointQualifier =
      runtimeQualifier ||
      (runtimeTarget && runtimeTarget.toLowerCase() !== 'default'
        ? runtimeTarget
        : 'DEFAULT');
    if (runtimeArn && !/^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/.test(runtimeEndpointQualifier)) {
      throw new Error('the AgentCore runtime endpoint qualifier is invalid');
    }
    // Invoke and stop authorize both the base runtime and the qualified
    // runtime-endpoint resource, including DEFAULT.
    const runtimeEndpointArn = runtimeArn
      ? `${runtimeArn}/runtime-endpoint/${runtimeEndpointQualifier}`
      : '';

    let supervisorImage: ecs.ContainerImage | undefined;
    let supervisorEcrRepositoryName: string | undefined;
    if (!agentCore) {
      if (typeof props.supervisorImage === 'string' && props.supervisorImage) {
        supervisorImage = ecs.ContainerImage.fromRegistry(props.supervisorImage);
        supervisorEcrRepositoryName = privateEcrRepositoryName(props.supervisorImage);
      } else if (typeof props.supervisorImage !== 'string' && props.supervisorImage) {
        supervisorImage = props.supervisorImage;
      } else if (props.supervisorAssetPath) {
        supervisorImage = ecs.ContainerImage.fromAsset(props.supervisorAssetPath, {
          // Match the task runtime platform, including on a developer's x86 host.
          platform: ecrAssets.Platform.LINUX_ARM64,
        });
      }
      if (!supervisorImage) {
        throw new Error(
          'the factory stack needs a supervisor image — pass -c factorySupervisorImage=<image-uri> or -c factorySupervisorAsset=<path-to-docker-context>',
        );
      }
    }
    if (!agentCore && !props.gatewayUrl) {
      throw new Error(
        'the factory stack needs a gateway URL for supervisors — pass -c factoryGatewayUrl=<url>',
      );
    }
    if (!props.workspaceBucket) {
      throw new Error(
        'the factory stack needs an S3 workspace bucket — pass -c factoryWorkspaceBucket=<bucket>',
      );
    }

    const namespace = props.namespace || 'default';
    const logPrefix = props.logPrefix || 'logs';
    const workspacePrefix = props.workspacePrefix || 'workspaces';
    const outboxKeyPrefix = DEFAULT_OUTBOX_KEY_PREFIX;
    const hostedEnvironment = {
      SPINLOOP_FACTORY_CONFIG_DIR: '/var/task/config',
      SPINLOOP_FACTORY_WORKSPACE_BUCKET: props.workspaceBucket ?? '',
      SPINLOOP_FACTORY_WORKSPACE_PREFIX: workspacePrefix,
    };
    const lambdaRetention = (props.config.lambdaLogRetentionDays ?? 3) as logs.RetentionDays;
    const supervisorRetention = (props.config.logRetentionDays ?? lambdaRetention) as logs.RetentionDays;

    // Durable state is deliberately retained. The CLI has already described
    // an existing table and bucket; import those instead of asking
    // CloudFormation to create a name conflict. A missing resource takes the
    // normal create path.
    const tableName = props.tableName || DEFAULT_TABLE_NAME;
    let table: dynamodb.ITable;
    let tableStreamArn: string | undefined;
    if (props.tableExisting) {
      if (!props.tableStreamArn) {
        throw new Error('an existing factory table needs its live stream ARN for import');
      }
      table = dynamodb.Table.fromTableAttributes(this, 'FactoryTable', {
        tableName,
        tableStreamArn: props.tableStreamArn,
      });
      tableStreamArn = props.tableStreamArn;
    } else {
      const created = new dynamodb.Table(this, 'FactoryTable', {
        tableName,
        partitionKey: { name: 'ns', type: dynamodb.AttributeType.STRING },
        sortKey: { name: 'k', type: dynamodb.AttributeType.STRING },
        billingMode: dynamodb.BillingMode.PAY_PER_REQUEST,
        stream: dynamodb.StreamViewType.NEW_AND_OLD_IMAGES,
        pointInTimeRecoverySpecification: { pointInTimeRecoveryEnabled: true },
        removalPolicy: cdk.RemovalPolicy.RETAIN,
      });
      table = created;
      tableStreamArn = created.tableStreamArn;
    }
    if (!tableStreamArn) {
      throw new Error('the factory state table needs a DynamoDB stream for dispatch');
    }

    let logBucket: s3.IBucket;
    if (props.logBucketExisting) {
      if (!props.logBucketName) {
        throw new Error('an existing factory log bucket needs a stable bucket name');
      }
      logBucket = s3.Bucket.fromBucketName(this, 'FactoryLogsBucket', props.logBucketName);
    } else {
      logBucket = new s3.Bucket(this, 'FactoryLogsBucket', {
        bucketName: props.logBucketName || undefined,
        encryption: s3.BucketEncryption.S3_MANAGED,
        blockPublicAccess: s3.BlockPublicAccess.BLOCK_ALL,
        enforceSSL: true,
        versioned: true,
        removalPolicy: cdk.RemovalPolicy.RETAIN,
      });
    }
    const workspaceBucket = s3.Bucket.fromBucketName(
      this,
      'FactoryWorkspaceBucketImport',
      props.workspaceBucket!,
    );

    const apiLogGroup = new logs.LogGroup(this, 'FactoryApiLogGroup', {
      logGroupName: '/cloud-vm-llm/lambda/factory-api',
      retention: lambdaRetention,
      removalPolicy: cdk.RemovalPolicy.DESTROY,
    });
    const pipeLogGroup = new logs.LogGroup(this, 'FactoryPipeLogGroup', {
      logGroupName: '/cloud-vm-llm/pipes/factory-dispatch',
      retention: lambdaRetention,
      removalPolicy: cdk.RemovalPolicy.DESTROY,
    });

    // Each principal gets only the data, log, and workspace permissions it
    // needs. In particular, the API does not get ECS RunTask and the pipe does
    // not get S3 or general DynamoDB table access.
    const apiRole = new iam.Role(this, 'FactoryApiRole', {
      assumedBy: new iam.ServicePrincipal('lambda.amazonaws.com'),
    });
    grantFactoryTable(apiRole, table, FACTORY_API_TABLE_ACTIONS, namespace);
    grantFactoryLogs(apiRole, logBucket, logPrefix);
    grantFactoryApiStagingRead(apiRole, workspaceBucket, workspacePrefix);
    apiRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['secretsmanager:GetSecretValue'],
        resources: [apiTokenSecretArn],
      }),
    );
    // Hosted admission derives attempt credentials from the recorded runtime
    // secret and pins its version. The dispatcher only carries the reference;
    // this read belongs to the API role that performs admission.
    if (factoryApiSecretArn?.includes('*')) {
      throw new Error('the AgentCore factory API secret ARN must be exact');
    }
    if (factoryApiSecretArn) {
      apiRole.addToPolicy(
        new iam.PolicyStatement({
          actions: ['secretsmanager:GetSecretValue', 'secretsmanager:DescribeSecret'],
          resources: [factoryApiSecretArn],
        }),
      );
    }
    apiRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['logs:CreateLogStream', 'logs:PutLogEvents'],
        resources: [apiLogGroup.logGroupArn, `${apiLogGroup.logGroupArn}:*`],
      }),
    );

    const apiFn = new lambda.Function(this, 'FactoryApiFn', {
      description: 'The spinloop hosted factory work-list API',
      runtime: lambda.Runtime.PROVIDED_AL2,
      architecture: lambda.Architecture.ARM_64,
      code: lambda.Code.fromAsset(assetPath),
      // The ZIP's bootstrap binary is the entrypoint; CDK requires this string
      // for a custom runtime but Lambda does not invoke it as a handler.
      handler: 'bootstrap',
      timeout: cdk.Duration.seconds(30),
      memorySize: 512,
      role: apiRole,
      logGroup: apiLogGroup,
      environment: {
        SPINLOOP_FACTORY_LAMBDA: '1',
        // The CLI's explicit --dispatch override must win over the staged
        // YAML as well as over the CDK context. The API otherwise seeds the
        // old backend's outbox contract while the pipe selects the new one.
        SPINLOOP_FACTORY_DISPATCH: dispatch,
        SPINLOOP_FACTORY_API_TOKEN_SECRET_ARN: apiTokenSecretArn,
        SPINLOOP_FACTORY_TABLE: table.tableName,
        SPINLOOP_FACTORY_LOG_BUCKET: logBucket.bucketName,
        SPINLOOP_FACTORY_LOG_PREFIX: logPrefix,
        SPINLOOP_FACTORY_NAMESPACE: namespace,
        ...hostedEnvironment,
        ...(props.gatewayUrl ? { SPINLOOP_FACTORY_GATEWAY_URL: props.gatewayUrl } : {}),
      },
    });
    const apiUrl = apiFn.addFunctionUrl({
      // The factory bearer token is the caller gate, just as for the gateway.
      authType: lambda.FunctionUrlAuthType.NONE,
      // Preserve streamed factory responses rather than buffering them.
      invokeMode: lambda.InvokeMode.RESPONSE_STREAM,
    });

    let agentCoreDispatcherFn: lambda.Function | undefined;
    let agentCoreRecoveryFn: lambda.Function | undefined;
    let fargateResources: {
      cluster: ecs.Cluster;
      taskDefinition: ecs.FargateTaskDefinition;
      taskSubnets: ec2.ISubnet[];
      supervisorSg: ec2.SecurityGroup;
      executionRole: iam.Role;
      taskRole: iam.Role;
    } | undefined;

    if (!agentCore) {
      const supervisorLogGroup = new logs.LogGroup(this, 'FactorySupervisorLogGroup', {
        logGroupName: '/cloud-vm-llm/ecs/factory-supervisor',
        retention: supervisorRetention,
        removalPolicy: cdk.RemovalPolicy.DESTROY,
      });

      // Fargate needs an awsvpc network. Reuse the control plane's private
      // subnets when supplied; otherwise create private, NAT-routed subnets so
      // the fallback is explicit and tasks never receive public IPs.
      let vpc: ec2.IVpc;
      let taskSubnets: ec2.ISubnet[];
      if (props.vpcId) {
        const subnetIds = list(props.privateSubnetIds);
        const subnetAzs = list(props.privateSubnetAZs);
        if (subnetIds.length === 0) {
          throw new Error(
            'the factory stack needs at least one private subnet id — pass -c factoryPrivateSubnetIds=<id,id,...>',
          );
        }
        if (subnetAzs.length !== subnetIds.length) {
          throw new Error(
            `the factory stack needs one availability zone per subnet id (got ${subnetIds.length} ids, ${subnetAzs.length} zones) — pass -c factoryPrivateSubnetAZs=<az,az,...> in the same order`,
          );
        }
        vpc = ec2.Vpc.fromVpcAttributes(this, 'FactoryVpc', {
          vpcId: props.vpcId,
          availabilityZones: subnetAzs,
          privateSubnetIds: subnetIds,
        });
        taskSubnets = vpc.privateSubnets;
      } else {
        if (props.privateSubnetIds || props.privateSubnetAZs) {
          throw new Error(
            'the factory stack private subnet settings require factoryVpcId=<vpc-id>',
          );
        }
        vpc = new ec2.Vpc(this, 'FactoryVpc', {
          maxAzs: 2,
          natGateways: 1,
          subnetConfiguration: [
            { name: 'public', subnetType: ec2.SubnetType.PUBLIC },
            { name: 'private', subnetType: ec2.SubnetType.PRIVATE_WITH_EGRESS },
          ],
        });
        taskSubnets = vpc.privateSubnets;
      }

      const supervisorSg = new ec2.SecurityGroup(this, 'FactorySupervisorSg', {
        vpc,
        description: 'The spinloop factory supervisor - outbound only',
        allowAllOutbound: true,
      });
      const cluster = new ecs.Cluster(this, 'FactoryCluster', {
        clusterName: DEFAULT_CLUSTER_NAME,
        vpc,
        enableFargateCapacityProviders: true,
      });

      const executionRole = new iam.Role(this, 'FactorySupervisorExecutionRole', {
        assumedBy: new iam.ServicePrincipal('ecs-tasks.amazonaws.com'),
      });
      // GetAuthorizationToken is account-wide in IAM; the other ECR actions
      // must be restricted to the selected repository.
      executionRole.addToPolicy(
        new iam.PolicyStatement({
          actions: ['ecr:GetAuthorizationToken'],
          resources: ['*'],
        }),
      );
      // Asset and ECR container images grant pull on their actual repository
      // when bound to the task. A private ECR registry URI needs the same
      // repository-scoped grant here.
      if (supervisorEcrRepositoryName) {
        ecr.Repository.fromRepositoryName(
          this,
          'FactorySupervisorEcrRepository',
          supervisorEcrRepositoryName,
        ).grant(
          executionRole,
          'ecr:BatchGetImage',
          'ecr:BatchCheckLayerAvailability',
          'ecr:GetDownloadUrlForLayer',
        );
      }
      executionRole.addToPolicy(
        new iam.PolicyStatement({
          actions: ['logs:CreateLogStream', 'logs:PutLogEvents'],
          resources: [
            supervisorLogGroup.logGroupArn,
            `${supervisorLogGroup.logGroupArn}:*`,
          ],
        }),
      );

      const taskRole = new iam.Role(this, 'FactorySupervisorTaskRole', {
        assumedBy: new iam.ServicePrincipal('ecs-tasks.amazonaws.com'),
      });
      grantFactoryTable(taskRole, table, FACTORY_SUPERVISOR_TABLE_ACTIONS, namespace);
      grantFactoryLogs(taskRole, logBucket, logPrefix);
      taskRole.addToPolicy(
        new iam.PolicyStatement({
          actions: ['secretsmanager:GetSecretValue'],
          resources: [runtimeEnvironmentSecretArn],
        }),
      );
      grantFactoryWorkspace(taskRole, workspaceBucket, workspacePrefix);
      grantFactoryLaunchReads(taskRole, workspaceBucket, workspacePrefix);
      // Abort intents stop the supervisor's own ECS task. StopTask's resource is
      // the task ARN; the ecs:cluster condition keeps that grant on this cluster.
      taskRole.addToPolicy(
        new iam.PolicyStatement({
          actions: ['ecs:StopTask'],
          resources: [cluster.arnForTasks('*')],
          conditions: { StringEquals: { 'ecs:cluster': cluster.clusterArn } },
        }),
      );

      const taskDefinition = new ecs.FargateTaskDefinition(this, 'FactoryTaskDefinition', {
        family: DEFAULT_TASK_FAMILY,
        cpu: 512,
        memoryLimitMiB: 2048,
        runtimePlatform: {
          operatingSystemFamily: ecs.OperatingSystemFamily.LINUX,
          cpuArchitecture: ecs.CpuArchitecture.ARM64,
        },
        executionRole,
        taskRole,
      });
      taskDefinition.addContainer('FactorySupervisorContainer', {
        containerName: 'supervisor',
        image: supervisorImage!,
        essential: true,
        logging: ecs.LogDrivers.awsLogs({
          logGroup: supervisorLogGroup,
          streamPrefix: 'supervisor',
        }),
        environment: {
          SPINLOOP_FACTORY_ENV_SECRET_ARN: runtimeEnvironmentSecretArn,
          AWS_REGION: this.region,
          AWS_DEFAULT_REGION: this.region,
          SPINLOOP_FACTORY_DISPATCH: 'fargate',
          SPINLOOP_FACTORY_SUPERVISOR: '1',
          SPINLOOP_FACTORY_CLUSTER: cluster.clusterName,
          SPINLOOP_FACTORY_REGION: this.region,
          SPINLOOP_FACTORY_TABLE: table.tableName,
          SPINLOOP_FACTORY_LOG_BUCKET: logBucket.bucketName,
          SPINLOOP_FACTORY_LOG_PREFIX: logPrefix,
          SPINLOOP_FACTORY_NAMESPACE: namespace,
          ...hostedEnvironment,
          SPINLOOP_FACTORY_TASK_DEFINITION: DEFAULT_TASK_FAMILY,
          SPINLOOP_FACTORY_SUBNETS: taskSubnets.map((subnet) => subnet.subnetId).join(','),
          SPINLOOP_FACTORY_SECURITY_GROUPS: supervisorSg.securityGroupId,
          SPINLOOP_FACTORY_ASSIGN_PUBLIC_IP: 'false',
          SPINLOOP_FACTORY_GATEWAY: props.gatewayUrl ?? '',
          SPINLOOP_FACTORY_LOG_GROUP: supervisorLogGroup.logGroupName,
          SPINLOOP_FACTORY_CONTAINER_NAME: 'supervisor',
          ...(props.gatewayUrl ? { SPINLOOP_FACTORY_GATEWAY_URL: props.gatewayUrl } : {}),
        },
      });
      fargateResources = {
        cluster,
        taskDefinition,
        taskSubnets,
        supervisorSg,
        executionRole,
        taskRole,
      };
    } else {
      const agentCoreIdentityEnvironment = {
        SPINLOOP_FACTORY_API_URL: factoryApiUrl || apiUrl.url,
        ...(runtimeArn ? { SPINLOOP_FACTORY_RUNTIME_ARN: runtimeArn } : {}),
        ...(runtimeQualifier ? { SPINLOOP_FACTORY_RUNTIME_QUALIFIER: runtimeQualifier } : {}),
        ...(runtimeRegion ? { SPINLOOP_FACTORY_RUNTIME_REGION: runtimeRegion } : {}),
        ...(runtimeTarget ? { SPINLOOP_FACTORY_RUNTIME_TARGET: runtimeTarget } : {}),
        ...(factoryApiSecretArn
          ? { SPINLOOP_FACTORY_API_SECRET_ARN: factoryApiSecretArn }
          : {}),
      };
      // Recovery is a separate direct-Lambda entrypoint so the public Function
      // URL keeps its streaming bearer-token adapter. It shares the API role,
      // which alone can read S3 evidence and derive attempt credentials.
      agentCoreRecoveryFn = new lambda.Function(this, 'FactoryAgentCoreRecoveryFn', {
        description: 'The spinloop hosted factory internal attempt recovery entrypoint',
        runtime: lambda.Runtime.PROVIDED_AL2,
        architecture: lambda.Architecture.ARM_64,
        code: lambda.Code.fromAsset(assetPath),
        handler: 'bootstrap',
        timeout: cdk.Duration.seconds(60),
        memorySize: 512,
        role: apiRole,
        logGroup: apiLogGroup,
        environment: {
          SPINLOOP_FACTORY_RECOVERY_LAMBDA: '1',
          SPINLOOP_FACTORY_DISPATCH: 'agentcore',
          SPINLOOP_FACTORY_API_TOKEN_SECRET_ARN: apiTokenSecretArn,
          SPINLOOP_FACTORY_TABLE: table.tableName,
          SPINLOOP_FACTORY_LOG_BUCKET: logBucket.bucketName,
          SPINLOOP_FACTORY_LOG_PREFIX: logPrefix,
          SPINLOOP_FACTORY_NAMESPACE: namespace,
          ...hostedEnvironment,
          ...(props.gatewayUrl ? { SPINLOOP_FACTORY_GATEWAY_URL: props.gatewayUrl } : {}),
          ...agentCoreIdentityEnvironment,
        },
      });
      const dispatcherLogGroup = new logs.LogGroup(this, 'FactoryAgentCoreDispatcherLogGroup', {
        logGroupName: '/cloud-vm-llm/lambda/factory-agentcore-dispatcher',
        retention: lambdaRetention,
        removalPolicy: cdk.RemovalPolicy.DESTROY,
      });
      const dispatcherRole = new iam.Role(this, 'FactoryAgentCoreDispatcherRole', {
        assumedBy: new iam.ServicePrincipal('lambda.amazonaws.com'),
      });
      grantFactoryTable(
        dispatcherRole,
        table,
        FACTORY_DISPATCHER_TABLE_ACTIONS,
        namespace,
      );
      dispatcherRole.addToPolicy(
        new iam.PolicyStatement({
          actions: ['logs:CreateLogStream', 'logs:PutLogEvents'],
          resources: [dispatcherLogGroup.logGroupArn, `${dispatcherLogGroup.logGroupArn}:*`],
        }),
      );
      // The dispatcher carries the secret reference into the invocation
      // payload; it never reads the secret. The custom runtime's execution
      // role owns secret reads. Bootstrap remains permission-free for
      // AgentCore invoke/stop until a runtime has been deployed.
      if (runtimeArn) {
        dispatcherRole.addToPolicy(
          new iam.PolicyStatement({
            actions: [
              'bedrock-agentcore:InvokeAgentRuntime',
              'bedrock-agentcore:StopRuntimeSession',
            ],
            resources: [runtimeArn, runtimeEndpointArn],
          }),
        );
        grantFactoryContextBundleWrites(
          dispatcherRole,
          workspaceBucket,
          workspacePrefix,
        );
      }
      if (!agentCoreRecoveryFn) {
        throw new Error('the AgentCore recovery function was not provisioned');
      }
      dispatcherRole.addToPolicy(
        new iam.PolicyStatement({
          actions: ['lambda:InvokeFunction'],
          resources: [agentCoreRecoveryFn.functionArn],
        }),
      );
      agentCoreDispatcherFn = new lambda.Function(this, 'FactoryAgentCoreDispatcherFn', {
        description: 'The spinloop hosted factory AgentCore dispatcher',
        runtime: lambda.Runtime.PROVIDED_AL2,
        architecture: lambda.Architecture.ARM_64,
        code: lambda.Code.fromAsset(assetPath),
        handler: 'bootstrap',
        // AgentCore invocation has a two-minute deadline and renews its
        // durable lease during the call. Thirty seconds could terminate the
        // dispatcher before either the returned marker or first renewal.
        timeout: cdk.Duration.seconds(300),
        memorySize: 512,
        role: dispatcherRole,
        logGroup: dispatcherLogGroup,
        environment: {
          SPINLOOP_FACTORY_AGENTCORE_DISPATCHER: '1',
          SPINLOOP_FACTORY_DISPATCH: 'agentcore',
          SPINLOOP_FACTORY_TABLE: table.tableName,
          SPINLOOP_FACTORY_LOG_BUCKET: logBucket.bucketName,
          SPINLOOP_FACTORY_LOG_PREFIX: logPrefix,
          SPINLOOP_FACTORY_NAMESPACE: namespace,
          SPINLOOP_FACTORY_LOG_GROUP: dispatcherLogGroup.logGroupName,
          ...hostedEnvironment,
          ...(props.gatewayUrl ? { SPINLOOP_FACTORY_GATEWAY_URL: props.gatewayUrl } : {}),
          ...agentCoreIdentityEnvironment,
          SPINLOOP_FACTORY_RECOVERY_FUNCTION_ARN: agentCoreRecoveryFn.functionArn,
        },
      });
    }

    const pipeDlq = new sqs.Queue(this, 'FactoryPipeDlq', {
      encryption: sqs.QueueEncryption.SQS_MANAGED,
      enforceSSL: true,
      removalPolicy: cdk.RemovalPolicy.DESTROY,
    });
    const pipeRole = new iam.Role(this, 'FactoryPipeRole', {
      assumedBy: new iam.ServicePrincipal('pipes.amazonaws.com'),
    });
    // Only the pipe may send failed stream records to this queue. Use an
    // explicit grant rather than grantSendMessages, which also adds queue
    // metadata/read permissions that the pipe does not need.
    pipeRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['sqs:SendMessage'],
        resources: [pipeDlq.queueArn],
      }),
    );
    pipeRole.addToPolicy(
      new iam.PolicyStatement({
        actions: [
          'dynamodb:DescribeStream',
          'dynamodb:GetRecords',
          'dynamodb:GetShardIterator',
        ],
        resources: [tableStreamArn],
      }),
    );
    // ListStreams is an account/region list operation, not a stream-resource
    // operation. IAM therefore requires '*' here; the read operations above
    // remain scoped to this table's stream ARN.
    pipeRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['dynamodb:ListStreams'],
        resources: ['*'],
      }),
    );
    if (agentCore) {
      if (!agentCoreDispatcherFn) {
        throw new Error('the AgentCore dispatcher was not provisioned');
      }
      pipeRole.addToPolicy(
        new iam.PolicyStatement({
          actions: ['lambda:InvokeFunction'],
          resources: [agentCoreDispatcherFn.functionArn],
        }),
      );
    } else {
      const fargate = fargateResources;
      if (!fargate) {
        throw new Error('the Fargate supervisor was not provisioned');
      }
      pipeRole.addToPolicy(
        new iam.PolicyStatement({
          actions: ['ecs:RunTask'],
          resources: [fargate.cluster.clusterArn, fargate.taskDefinition.taskDefinitionArn],
        }),
      );
      // RunTask needs to pass both roles into the ECS service. Restrict the
      // grant to those two roles and to the ECS task service principal.
      pipeRole.addToPolicy(
        new iam.PolicyStatement({
          actions: ['iam:PassRole'],
          resources: [fargate.executionRole.roleArn, fargate.taskRole.roleArn],
          conditions: {
            StringEquals: { 'iam:PassedToService': 'ecs-tasks.amazonaws.com' },
          },
        }),
      );
    }
    pipeRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['logs:CreateLogStream', 'logs:PutLogEvents'],
        resources: [pipeLogGroup.logGroupArn, `${pipeLogGroup.logGroupArn}:*`],
      }),
    );

    // CloudFormation has no L2 Pipe construct in this CDK version, so use the
    // L1 resource directly. The filter prevents ordinary item/state writes
    // from starting supervisors; only outbox rows explicitly marked
    // dispatch:true and matching the selected backend's admission contract
    // take the fast path. AgentCore rows are asynchronous; legacy Fargate rows
    // have async false or absent.
    const asyncPattern = agentCore
      ? { async: { BOOL: [true] } }
      : {
          $or: [
            { async: { BOOL: [false] } },
            { async: { BOOL: [{ exists: false }] } },
          ],
        };
    // AgentCore dispatch starts from a running row, while AbortAttempt writes
    // a separate pending control row. Keep those operations distinct so a
    // pending dispatch or a running/terminal abort control is not delivered.
    const admissionPattern = agentCore
      ? {
          $or: [
            {
              status: { S: ['running'] },
              operation: { S: ['dispatch'] },
            },
            {
              status: { S: ['pending'] },
              operation: { S: ['abort'] },
            },
          ],
        }
      : { status: { S: ['pending'] } };
    const pipeTarget: {
      target: string;
      targetParameters: pipes.CfnPipe.PipeTargetParametersProperty;
    } = agentCore
      ? {
          target: agentCoreDispatcherFn!.functionArn,
          targetParameters: {
            lambdaFunctionParameters: { invocationType: 'REQUEST_RESPONSE' },
            inputTemplate: JSON.stringify({
              attemptId: '<$.dynamodb.NewImage.attemptId.S>',
            }),
          },
        }
      : {
          target: fargateResources!.cluster.clusterArn,
          targetParameters: {
            ecsTaskParameters: {
              taskDefinitionArn: fargateResources!.taskDefinition.taskDefinitionArn,
              launchType: 'FARGATE',
              taskCount: 1,
              overrides: {
                containerOverrides: [
                  {
                    name: 'supervisor',
                    environment: [
                      {
                        name: 'SPINLOOP_FACTORY_ATTEMPT_ID',
                        // Only the small attempt identity crosses the ECS override
                        // boundary. The supervisor reads the full durable row from
                        // DynamoDB, avoiding the 8 KiB container-override limit.
                        value: '$.dynamodb.NewImage.attemptId.S',
                      },
                    ],
                  },
                ],
              },
              networkConfiguration: {
                awsvpcConfiguration: {
                  subnets: fargateResources!.taskSubnets.map((subnet) => subnet.subnetId),
                  securityGroups: [fargateResources!.supervisorSg.securityGroupId],
                  assignPublicIp: 'DISABLED',
                },
              },
            },
          },
        };

    new pipes.CfnPipe(this, 'FactoryPipe', {
      name: DEFAULT_PIPE_NAME,
      description: agentCore
        ? 'DynamoDB factory outbox to AgentCore dispatcher'
        : 'DynamoDB factory outbox to ECS Fargate supervisor',
      roleArn: pipeRole.roleArn,
      source: tableStreamArn,
      sourceParameters: {
        dynamoDbStreamParameters: {
          startingPosition: 'TRIM_HORIZON',
          // ECS RunTask targets start one task for one attempt id; Pipes does
          // not support a multi-record batch for this target.
          batchSize: 1,
          deadLetterConfig: { arn: pipeDlq.queueArn },
          maximumBatchingWindowInSeconds: 0,
          maximumRecordAgeInSeconds: PIPE_MAXIMUM_RECORD_AGE_SECONDS,
          maximumRetryAttempts: 3,
          onPartialBatchItemFailure: 'AUTOMATIC_BISECT',
        },
        filterCriteria: {
          filters: [
            {
              pattern: JSON.stringify({
                eventName: ['INSERT', 'MODIFY'],
                dynamodb: {
                  Keys: {
                    ns: { S: [namespace] },
                    k: { S: [{ prefix: outboxKeyPrefix }] },
                  },
                  NewImage: {
                    // Priority/audit outbox rows can carry dispatch:false (or
                    // no dispatch field); only an explicit true starts a task.
                    dispatch: { BOOL: [true] },
                    // Fargate admits pending claims. AgentCore admits running
                    // dispatch rows and pending abort-control rows only.
                    ...admissionPattern,
                    // Custom asynchronous attempts own their invocation path.
                    // Legacy Fargate rows predate the async field, so match
                    // both an explicit false and an absent async.BOOL leaf.
                    ...asyncPattern,
                  },
                },
              }),
            },
          ],
        },
      },
      ...pipeTarget,
      logConfiguration: {
        level: 'INFO',
        cloudwatchLogsLogDestination: { logGroupArn: pipeLogGroup.logGroupArn },
      },
    });

    new cdk.CfnOutput(this, 'FactoryApiUrl', { value: apiUrl.url });
    new cdk.CfnOutput(this, 'FactoryTableName', { value: table.tableName });
    new cdk.CfnOutput(this, 'FactoryNamespace', { value: namespace });
    new cdk.CfnOutput(this, 'FactoryLogBucket', { value: logBucket.bucketName });
    new cdk.CfnOutput(this, 'FactoryLogPrefix', { value: logPrefix });
    new cdk.CfnOutput(this, 'FactoryWorkspaceBucket', { value: props.workspaceBucket ?? '' });
    new cdk.CfnOutput(this, 'FactoryWorkspacePrefix', { value: workspacePrefix });
    if (agentCore) {
      new cdk.CfnOutput(this, 'FactoryAgentCoreDispatcherArn', {
        value: agentCoreDispatcherFn!.functionArn,
      });
      new cdk.CfnOutput(this, 'FactoryAgentCoreRecoveryArn', {
        value: agentCoreRecoveryFn!.functionArn,
      });
    } else {
      const fargate = fargateResources!;
      new cdk.CfnOutput(this, 'FactoryClusterName', { value: fargate.cluster.clusterName });
      new cdk.CfnOutput(this, 'FactoryTaskDefinitionName', { value: fargate.taskDefinition.family });
    }
    new cdk.CfnOutput(this, 'FactoryPipeName', { value: DEFAULT_PIPE_NAME });
    new cdk.CfnOutput(this, 'Region', { value: this.region });
  }
}
