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
  /**
   * Path to the staged factory API ZIP. The ZIP contains the custom-runtime
   * binary and the sanitized factory configuration. Required except when
   * `destroyMode` is set.
   */
  assetPath?: string;
  /** ARN of the Secrets Manager object holding the factory API bearer token. */
  apiTokenSecretArn?: string;
  /** ARN of the Secrets Manager object holding the supervisor environment JSON. */
  runtimeEnvironmentSecretArn?: string;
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
const FACTORY_API_TABLE_ACTIONS = [
  'dynamodb:GetItem',
  'dynamodb:Query',
  'dynamodb:PutItem',
  'dynamodb:DeleteItem',
  'dynamodb:ConditionCheckItem',
  'dynamodb:TransactWriteItems',
];
const FACTORY_SUPERVISOR_TABLE_ACTIONS = [
  'dynamodb:GetItem',
  'dynamodb:Query',
  'dynamodb:PutItem',
  'dynamodb:DeleteItem',
  'dynamodb:ConditionCheckItem',
  'dynamodb:TransactWriteItems',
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

function grantFactoryLogs(role: iam.Role, bucket: s3.IBucket, prefix: string): void {
  const normalized = prefix.replace(/\/+$/, '');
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
}

function grantFactoryWorkspace(role: iam.Role, bucket: s3.IBucket, prefix: string): void {
  const normalized = prefix.replace(/\/+$/, '');
  role.addToPolicy(
    new iam.PolicyStatement({
      actions: ['s3:GetObject', 's3:PutObject'],
      resources: [bucket.arnForObjects(`${normalized}/items/*`)],
    }),
  );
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
    const runtimeEnvironmentSecretArn = props.runtimeEnvironmentSecretArn ?? '';
    if (!runtimeEnvironmentSecretArn) {
      throw new Error(
        'the factory stack needs the supervisor environment secret ARN — pass -c factoryRuntimeEnvironmentSecretArn=<arn>',
      );
    }
    let supervisorImage: ecs.ContainerImage | undefined;
    let supervisorEcrRepositoryName: string | undefined;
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
    if (!props.gatewayUrl) {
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

    const apiLogGroup = new logs.LogGroup(this, 'FactoryApiLogGroup', {
      logGroupName: '/cloud-vm-llm/lambda/factory-api',
      retention: lambdaRetention,
      removalPolicy: cdk.RemovalPolicy.DESTROY,
    });
    const supervisorLogGroup = new logs.LogGroup(this, 'FactorySupervisorLogGroup', {
      logGroupName: '/cloud-vm-llm/ecs/factory-supervisor',
      retention: supervisorRetention,
      removalPolicy: cdk.RemovalPolicy.DESTROY,
    });
    const pipeLogGroup = new logs.LogGroup(this, 'FactoryPipeLogGroup', {
      logGroupName: '/cloud-vm-llm/pipes/factory-dispatch',
      retention: lambdaRetention,
      removalPolicy: cdk.RemovalPolicy.DESTROY,
    });

    // Each principal gets only the data and log permissions it needs. In
    // particular, the API does not get ECS RunTask and the pipe does not get
    // S3 or general DynamoDB table access.
    const apiRole = new iam.Role(this, 'FactoryApiRole', {
      assumedBy: new iam.ServicePrincipal('lambda.amazonaws.com'),
    });
    grantFactoryTable(apiRole, table, FACTORY_API_TABLE_ACTIONS, namespace);
    grantFactoryLogs(apiRole, logBucket, logPrefix);
    apiRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['secretsmanager:GetSecretValue'],
        resources: [apiTokenSecretArn],
      }),
    );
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
    if (props.workspaceBucket) {
      const workspaceBucket = s3.Bucket.fromBucketName(
        this,
        'FactoryWorkspaceBucketImport',
        props.workspaceBucket,
      );
      grantFactoryWorkspace(taskRole, workspaceBucket, workspacePrefix);
    }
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
      image: supervisorImage,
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
    pipeRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['ecs:RunTask'],
        resources: [cluster.clusterArn, taskDefinition.taskDefinitionArn],
      }),
    );
    // RunTask needs to pass both roles into the ECS service. Restrict the
    // grant to those two roles and to the ECS task service principal.
    pipeRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['iam:PassRole'],
        resources: [executionRole.roleArn, taskRole.roleArn],
        conditions: {
          StringEquals: { 'iam:PassedToService': 'ecs-tasks.amazonaws.com' },
        },
      }),
    );
    pipeRole.addToPolicy(
      new iam.PolicyStatement({
        actions: ['logs:CreateLogStream', 'logs:PutLogEvents'],
        resources: [pipeLogGroup.logGroupArn, `${pipeLogGroup.logGroupArn}:*`],
      }),
    );

    // CloudFormation has no L2 Pipe construct in this CDK version, so use the
    // L1 resource directly. The filter prevents ordinary item/state writes
    // from starting supervisors; only new or returned-to-pending outbox rows
    // explicitly marked dispatch:true take the fast path.
    new pipes.CfnPipe(this, 'FactoryPipe', {
      name: DEFAULT_PIPE_NAME,
      description: 'DynamoDB factory outbox to ECS Fargate supervisor',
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
                    // A failed claim can be released back to pending. That
                    // MODIFY must be delivered again; running/terminal updates
                    // must not start duplicate supervisors.
                    status: { S: ['pending'] },
                    // Custom asynchronous attempts own their invocation path.
                    // Legacy Fargate rows predate the async field, so match
                    // both an explicit false and an absent async.BOOL leaf.
                    $or: [
                      { async: { BOOL: [false] } },
                      { async: { BOOL: [{ exists: false }] } },
                    ],
                  },
                },
              }),
            },
          ],
        },
      },
      target: cluster.clusterArn,
      targetParameters: {
        ecsTaskParameters: {
          taskDefinitionArn: taskDefinition.taskDefinitionArn,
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
              subnets: taskSubnets.map((subnet) => subnet.subnetId),
              securityGroups: [supervisorSg.securityGroupId],
              assignPublicIp: 'DISABLED',
            },
          },
        },
      },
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
    new cdk.CfnOutput(this, 'FactoryClusterName', { value: cluster.clusterName });
    new cdk.CfnOutput(this, 'FactoryTaskDefinitionName', { value: taskDefinition.family });
    new cdk.CfnOutput(this, 'FactoryPipeName', { value: DEFAULT_PIPE_NAME });
    new cdk.CfnOutput(this, 'Region', { value: this.region });
  }
}
