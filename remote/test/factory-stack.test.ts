import * as cdk from 'aws-cdk-lib';
import { Match, Template } from 'aws-cdk-lib/assertions';
import * as fs from 'fs';
import * as os from 'os';
import * as path from 'path';
import { describe, expect, it } from 'vitest';
import { loadConfig } from '../lib/config';
import { FactoryStack, type FactoryStackProps } from '../lib/factory-stack';

// Keep tests hermetic: never read the developer's real .env.
const NO_DOTENV = path.join(os.tmpdir(), 'cloud-vm-llm-no-such-env');

function tempAsset(): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'cloud-vm-llm-factory-asset-'));
  fs.writeFileSync(path.join(dir, 'bootstrap'), '#!/bin/sh\n');
  fs.mkdirSync(path.join(dir, 'config'));
  fs.writeFileSync(path.join(dir, 'config', 'factory.yaml'), 'dispatch: fargate\n');
  return dir;
}

interface TestPolicyStatement {
  Action: string | string[];
  Resource?: unknown;
  Condition?: unknown;
  Effect?: string;
}

function policyStatements(template: Template): TestPolicyStatement[] {
  return Object.values(template.findResources('AWS::IAM::Policy')).flatMap(
    (policy) =>
      (
        policy as {
          Properties: { PolicyDocument: { Statement: TestPolicyStatement[] } };
        }
      ).Properties.PolicyDocument.Statement,
  );
}

function actionsOf(statement: TestPolicyStatement): string[] {
  return Array.isArray(statement.Action) ? statement.Action : [statement.Action];
}

function rolePolicyStatements(template: Template, roleLogicalId: string): TestPolicyStatement[] {
  return Object.values(template.findResources('AWS::IAM::Policy'))
    .filter((policy) =>
      JSON.stringify(
        (policy as { Properties: { Roles?: unknown } }).Properties.Roles,
      ).includes(roleLogicalId),
    )
    .flatMap(
      (policy) =>
        (
          policy as {
            Properties: { PolicyDocument: { Statement: TestPolicyStatement[] } };
          }
        ).Properties.PolicyDocument.Statement,
    );
}

function pipePattern(template: Template): unknown {
  const pipe = Object.values(template.findResources('AWS::Pipes::Pipe'))[0] as {
    Properties: {
      SourceParameters: {
        FilterCriteria: { Filters: Array<{ Pattern: string }> };
      };
    };
  };
  return JSON.parse(pipe.Properties.SourceParameters.FilterCriteria.Filters[0].Pattern);
}

// A small event-pattern matcher for the DynamoDB stream shape used by the
// pipe test. Arrays are alternatives, objects match recursively, and the
// prefix operator is the one used by the outbox key filter.
function matchesEventPattern(pattern: unknown, value: unknown): boolean {
  if (Array.isArray(pattern)) {
    return pattern.some((candidate) => matchesEventPattern(candidate, value));
  }
  if (pattern && typeof pattern === 'object') {
    const entries = Object.entries(pattern as Record<string, unknown>);
    const prefix = (pattern as { prefix?: unknown }).prefix;
    if (entries.length === 1 && typeof prefix === 'string') {
      return typeof value === 'string' && value.startsWith(prefix);
    }
    const exists = (pattern as { exists?: unknown }).exists;
    if (entries.length === 1 && typeof exists === 'boolean') {
      return (value !== undefined) === exists;
    }
    const alternatives = (pattern as { $or?: unknown }).$or;
    if (Array.isArray(alternatives)) {
      const remaining = Object.fromEntries(entries.filter(([key]) => key !== '$or'));
      return (
        alternatives.some((candidate) => matchesEventPattern(candidate, value)) &&
        matchesEventPattern(remaining, value)
      );
    }
    if (value === undefined || (value !== null && typeof value === 'object' && !Array.isArray(value))) {
      const record = value !== null && typeof value === 'object' && !Array.isArray(value)
        ? (value as Record<string, unknown>)
        : {};
      return entries.every(([key, expected]) =>
        matchesEventPattern(expected, record[key]),
      );
    }
  }
  return pattern === value;
}

function streamEvent(
  key: string,
  dispatch?: boolean,
  ns = 'nightly',
  eventName = 'INSERT',
  status = 'pending',
  asyncAttempt?: boolean,
  operation = 'dispatch',
) {
  return {
    eventName,
    dynamodb: {
      Keys: { ns: { S: ns }, k: { S: key } },
      NewImage: {
        ...(dispatch === undefined ? {} : { dispatch: { BOOL: dispatch } }),
        ...(asyncAttempt === undefined ? {} : { async: { BOOL: asyncAttempt } }),
        status: { S: status },
        operation: { S: operation },
      },
    },
  };
}

function factoryTemplate(overrides: Partial<FactoryStackProps> = {}): Template {
  const app = new cdk.App();
  const config = loadConfig(app, NO_DOTENV);
  return Template.fromStack(
    new FactoryStack(app, 'test-factory', {
      config,
      env: { region: config.region },
      assetPath: tempAsset(),
      apiTokenSecretArn: 'arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-api',
      runtimeEnvironmentSecretArn: 'arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-runtime',
      supervisorImage: 'public.ecr.aws/docker/library/amazon/amazon-ecs-python:3.11',
      tableName: 'factory-state-test',
      logBucketName: 'factory-logs-test',
      namespace: 'nightly',
      workspaceBucket: 'factory-workspaces-test',
      workspacePrefix: 'workspaces-test',
      gatewayUrl: 'https://gateway.test',
      ...overrides,
    }),
  );
}

function agentCoreTemplate(overrides: Partial<FactoryStackProps> = {}): Template {
  return factoryTemplate({
    dispatch: 'agentcore',
    // AgentCore bootstrap must not need any Fargate supervisor inputs.
    supervisorImage: '',
    supervisorAssetPath: '',
    runtimeEnvironmentSecretArn: '',
    ...overrides,
  });
}

describe('factory stack', () => {
  it('hosts the API as an ARM64 custom runtime behind an unauthenticated Function URL', () => {
    const template = factoryTemplate();

    template.hasResourceProperties('AWS::Lambda::Function', {
      Runtime: 'provided.al2',
      Architectures: ['arm64'],
      Handler: 'bootstrap',
      Environment: {
        Variables: Match.objectLike({
          SPINLOOP_FACTORY_LAMBDA: '1',
          SPINLOOP_FACTORY_API_TOKEN_SECRET_ARN: 'arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-api',
          SPINLOOP_FACTORY_TABLE: Match.anyValue(),
          SPINLOOP_FACTORY_LOG_BUCKET: Match.anyValue(),
          SPINLOOP_FACTORY_NAMESPACE: 'nightly',
        }),
      },
    });
    template.hasResourceProperties('AWS::Lambda::Url', {
      AuthType: 'NONE',
      InvokeMode: 'RESPONSE_STREAM',
    });
  });

  it('sets hosted config and workspace environment, marking only the supervisor', () => {
    const template = factoryTemplate();
    const fn = Object.values(template.findResources('AWS::Lambda::Function'))[0] as {
      Properties: { Environment: { Variables: Record<string, unknown> } };
    };
    const apiEnv = fn.Properties.Environment.Variables;
    expect(apiEnv).toMatchObject({
      SPINLOOP_FACTORY_CONFIG_DIR: '/var/task/config',
      SPINLOOP_FACTORY_WORKSPACE_BUCKET: 'factory-workspaces-test',
      SPINLOOP_FACTORY_WORKSPACE_PREFIX: 'workspaces-test',
    });
    expect(apiEnv).not.toHaveProperty('SPINLOOP_FACTORY_SUPERVISOR');

    const task = Object.values(template.findResources('AWS::ECS::TaskDefinition'))[0] as {
      Properties: {
        ContainerDefinitions: Array<{
          Environment: Array<{ Name: string; Value: string }>;
        }>;
      };
    };
    const supervisorEnv = Object.fromEntries(
      task.Properties.ContainerDefinitions[0].Environment.map((entry) => [
        entry.Name,
        entry.Value,
      ]),
    );
    expect(supervisorEnv).toMatchObject({
      SPINLOOP_FACTORY_CONFIG_DIR: '/var/task/config',
      SPINLOOP_FACTORY_WORKSPACE_BUCKET: 'factory-workspaces-test',
      SPINLOOP_FACTORY_WORKSPACE_PREFIX: 'workspaces-test',
      SPINLOOP_FACTORY_SUPERVISOR: '1',
    });
  });

  it('creates the ns/k state table and log bucket with retain-on-delete semantics', () => {
    const template = factoryTemplate();
    const tables = Object.values(template.findResources('AWS::DynamoDB::Table'));
    expect(tables).toHaveLength(1);
    expect(tables[0]).toMatchObject({
      DeletionPolicy: 'Retain',
      UpdateReplacePolicy: 'Retain',
      Properties: {
        TableName: 'factory-state-test',
        KeySchema: [
          { AttributeName: 'ns', KeyType: 'HASH' },
          { AttributeName: 'k', KeyType: 'RANGE' },
        ],
        AttributeDefinitions: [
          { AttributeName: 'ns', AttributeType: 'S' },
          { AttributeName: 'k', AttributeType: 'S' },
        ],
        StreamSpecification: { StreamViewType: 'NEW_AND_OLD_IMAGES' },
      },
    });

    const buckets = Object.values(template.findResources('AWS::S3::Bucket'));
    expect(buckets).toHaveLength(1);
    expect(buckets[0]).toMatchObject({
      DeletionPolicy: 'Retain',
      UpdateReplacePolicy: 'Retain',
      Properties: {
        BucketName: 'factory-logs-test',
        PublicAccessBlockConfiguration: {
          BlockPublicAcls: true,
          BlockPublicPolicy: true,
          IgnorePublicAcls: true,
          RestrictPublicBuckets: true,
        },
      },
    });
  });

  it('defines an ARM64 Fargate supervisor with bounded logs', () => {
    const template = factoryTemplate();

    template.hasResourceProperties('AWS::ECS::Cluster', {
      ClusterName: 'cloud-vm-llm-factory',
    });
    template.hasResourceProperties('AWS::ECS::TaskDefinition', {
      Family: 'cloud-vm-llm-factory-supervisor',
      RequiresCompatibilities: ['FARGATE'],
      NetworkMode: 'awsvpc',
      RuntimePlatform: {
        CpuArchitecture: 'ARM64',
        OperatingSystemFamily: 'LINUX',
      },
      ContainerDefinitions: Match.arrayWith([
        Match.objectLike({
          Name: 'supervisor',
          Essential: true,
          LogConfiguration: Match.objectLike({ LogDriver: 'awslogs' }),
        }),
      ]),
    });

    const logGroups = Object.values(template.findResources('AWS::Logs::LogGroup'));
    expect(logGroups).toHaveLength(3);
    for (const group of logGroups) {
      expect(group.Properties.RetentionInDays).toEqual(expect.any(Number));
    }
  });

  it('wires the outbox stream through a pipe to ECS RunTask', () => {
    const template = factoryTemplate();

    template.hasResourceProperties('AWS::Pipes::Pipe', {
      Name: 'cloud-vm-llm-factory-dispatch',
      SourceParameters: {
        DynamoDBStreamParameters: Match.objectLike({
          StartingPosition: 'TRIM_HORIZON',
          BatchSize: 1,
          DeadLetterConfig: { Arn: Match.anyValue() },
          MaximumRecordAgeInSeconds: 21600,
          MaximumRetryAttempts: 3,
          OnPartialBatchItemFailure: 'AUTOMATIC_BISECT',
        }),
        FilterCriteria: Match.objectLike({
          Filters: Match.arrayWith([
            Match.objectLike({ Pattern: Match.stringLikeRegexp('outbox#') }),
          ]),
        }),
      },
      TargetParameters: {
        EcsTaskParameters: Match.objectLike({
          LaunchType: 'FARGATE',
          TaskCount: 1,
          TaskDefinitionArn: Match.anyValue(),
          NetworkConfiguration: Match.objectLike({
            AwsvpcConfiguration: Match.objectLike({
              AssignPublicIp: 'DISABLED',
            }),
          }),
        }),
      },
    });

    const actions = policyStatements(template).flatMap(actionsOf);
    expect(actions).toEqual(
      expect.arrayContaining([
        'ecs:RunTask',
        'dynamodb:GetRecords',
        'dynamodb:GetShardIterator',
      ]),
    );
  });

  it('uses imported private subnets and disables public IP assignment', () => {
    const template = factoryTemplate({
      vpcId: 'vpc-test',
      privateSubnetIds: 'subnet-a,subnet-b',
      privateSubnetAZs: 'us-east-1b,us-east-1c',
    });

    template.hasResourceProperties('AWS::Pipes::Pipe', {
      TargetParameters: {
        EcsTaskParameters: Match.objectLike({
          NetworkConfiguration: Match.objectLike({
            AwsvpcConfiguration: Match.objectLike({
              Subnets: ['subnet-a', 'subnet-b'],
              AssignPublicIp: 'DISABLED',
            }),
          }),
        }),
      },
    });
    template.hasResourceProperties('AWS::ECS::TaskDefinition', {
      ContainerDefinitions: Match.arrayWith([
        Match.objectLike({
          Environment: Match.arrayWith([
            Match.objectLike({
              Name: 'SPINLOOP_FACTORY_SUBNETS',
              Value: 'subnet-a,subnet-b',
            }),
            Match.objectLike({
              Name: 'SPINLOOP_FACTORY_ASSIGN_PUBLIC_IP',
              Value: 'false',
            }),
          ]),
        }),
      ]),
    });
  });

  it('uses a private NAT-routed fallback instead of public task IPs', () => {
    const template = factoryTemplate();

    template.resourceCountIs('AWS::EC2::NatGateway', 1);
    template.hasResourceProperties('AWS::Pipes::Pipe', {
      TargetParameters: {
        EcsTaskParameters: Match.objectLike({
          NetworkConfiguration: Match.objectLike({
            AwsvpcConfiguration: Match.objectLike({ AssignPublicIp: 'DISABLED' }),
          }),
        }),
      },
    });
  });

  it('uses an encrypted pipe DLQ with only the pipe send permission', () => {
    const template = factoryTemplate();

    template.hasResourceProperties('AWS::SQS::Queue', {
      SqsManagedSseEnabled: true,
    });
    const send = policyStatements(template).find((statement) =>
      actionsOf(statement).includes('sqs:SendMessage'),
    );
    if (!send) {
      throw new Error('the pipe role has no SQS SendMessage grant');
    }
    expect(actionsOf(send)).toEqual(['sqs:SendMessage']);
    expect(JSON.stringify(send.Resource)).toContain('FactoryPipeDlq');
    const sqsStatements = policyStatements(template).filter((statement) =>
      actionsOf(statement).some((action) => action.startsWith('sqs:')),
    );
    expect(sqsStatements).toHaveLength(1);
  });

  it('admits only new or returned-to-pending outbox rows whose NewImage dispatch is true', () => {
    const template = factoryTemplate();
    const pipe = Object.values(template.findResources('AWS::Pipes::Pipe'))[0] as {
      Properties: {
        SourceParameters: {
          FilterCriteria: { Filters: Array<{ Pattern: string }> };
        };
      };
    };
    const pattern: unknown = JSON.parse(
      pipe.Properties.SourceParameters.FilterCriteria.Filters[0].Pattern,
    );
    const event = (
      key: string,
      dispatch?: boolean,
      ns = 'nightly',
      eventName = 'INSERT',
      status = 'pending',
      asyncAttempt?: boolean,
    ) => ({
      eventName,
      dynamodb: {
        Keys: { ns: { S: ns }, k: { S: key } },
        NewImage: {
          ...(dispatch === undefined ? {} : { dispatch: { BOOL: dispatch } }),
          ...(asyncAttempt === undefined ? {} : { async: { BOOL: asyncAttempt } }),
          status: { S: status },
        },
      },
    });

    expect(matchesEventPattern(pattern, event('outbox#normal', true))).toBe(true);
    expect(matchesEventPattern(pattern, event('outbox#legacy', true, 'nightly', 'INSERT', 'pending', false))).toBe(true);
    expect(matchesEventPattern(pattern, event('outbox#async', true, 'nightly', 'INSERT', 'pending', true))).toBe(false);
    expect(matchesEventPattern(pattern, event('outbox#priority', false))).toBe(false);
    expect(matchesEventPattern(pattern, event('outbox#audit'))).toBe(false);
    expect(matchesEventPattern(pattern, event('item#normal', true))).toBe(false);
    expect(matchesEventPattern(pattern, event('outbox#other', true, 'other-namespace'))).toBe(false);
    expect(
      matchesEventPattern(pattern, event('outbox#retry', true, 'nightly', 'MODIFY')),
    ).toBe(true);
    expect(
      matchesEventPattern(
        pattern,
        event('outbox#running', true, 'nightly', 'MODIFY', 'running'),
      ),
    ).toBe(false);
  });

  it('scopes pipe role passing, stream reads, and ListStreams correctly', () => {
    const template = factoryTemplate();
    const statements = policyStatements(template);
    const passRole = statements.find((statement) => actionsOf(statement).includes('iam:PassRole'));
    expect(passRole).toBeDefined();
    expect(passRole?.Condition).toEqual({
      StringEquals: { 'iam:PassedToService': 'ecs-tasks.amazonaws.com' },
    });
    expect(JSON.stringify(passRole?.Resource)).toContain('FactorySupervisorExecutionRole');
    expect(JSON.stringify(passRole?.Resource)).toContain('FactorySupervisorTaskRole');

    const listStreams = statements.find((statement) =>
      actionsOf(statement).includes('dynamodb:ListStreams'),
    );
    expect(listStreams?.Resource).toBe('*');
    const streamRead = statements.find((statement) =>
      actionsOf(statement).includes('dynamodb:GetRecords'),
    );
    expect(JSON.stringify(streamRead?.Resource)).toContain('StreamArn');
    expect(JSON.stringify(streamRead?.Resource)).not.toContain('"*"');
  });

  it('scopes private ECR pull access to the selected repository', () => {
    const template = factoryTemplate({
      supervisorImage:
        '123456789012.dkr.ecr.us-east-1.amazonaws.com/factory/supervisor:1',
    });
    const statements = policyStatements(template);
    const pull = statements.find((statement) =>
      actionsOf(statement).includes('ecr:BatchGetImage'),
    );
    if (!pull) {
      throw new Error('the execution role has no ECR pull grant');
    }
    expect(JSON.stringify(pull.Resource)).toContain('factory/supervisor');
    expect(JSON.stringify(pull.Resource)).not.toContain('"*"');
    const authorization = statements.find((statement) =>
      actionsOf(statement).includes('ecr:GetAuthorizationToken'),
    );
    expect(authorization?.Resource).toBe('*');
  });

  it('keeps only the required account-wide ECR authorization for a public registry image', () => {
    const template = factoryTemplate();
    const ecrStatements = policyStatements(template).filter((statement) =>
      actionsOf(statement).some((action) => action.startsWith('ecr:')),
    );
    expect(ecrStatements).toHaveLength(1);
    const authorization = ecrStatements[0];
    if (!authorization) {
      throw new Error('the execution role has no ECR authorization grant');
    }
    expect(actionsOf(authorization)).toEqual(['ecr:GetAuthorizationToken']);
    expect(authorization.Resource).toBe('*');
  });

  it('lets supervisors stop only tasks in the factory cluster', () => {
    const template = factoryTemplate();
    const stopTask = policyStatements(template).find((statement) =>
      actionsOf(statement).includes('ecs:StopTask'),
    );
    expect(stopTask).toBeDefined();
    expect(JSON.stringify(stopTask?.Resource)).toContain(':task/');
    expect(JSON.stringify(stopTask?.Resource)).toContain('FactoryCluster');
    expect(JSON.stringify(stopTask?.Resource)).toContain('/*');
    expect(JSON.stringify(stopTask?.Condition)).toContain('ecs:cluster');
    expect(JSON.stringify(stopTask?.Condition)).toContain('FactoryCluster');
  });

  it('emits deployment addresses and names without emitting the token', () => {
    const template = factoryTemplate();
    const outputs = template.findOutputs('*');
    expect(Object.keys(outputs).sort()).toEqual([
      'FactoryApiUrl',
      'FactoryClusterName',
      'FactoryLogBucket',
      'FactoryLogPrefix',
      'FactoryNamespace',
      'FactoryPipeName',
      'FactoryTableName',
      'FactoryTaskDefinitionName',
      'FactoryWorkspaceBucket',
      'FactoryWorkspacePrefix',
      'Region',
    ]);
    expect(JSON.stringify(outputs)).not.toContain('test-factory-token');
    expect(JSON.stringify(template.toJSON())).not.toContain('test-factory-token');
  });

  it('passes only secret references and the outbox attempt identity to the supervisor', () => {
    const template = factoryTemplate();

    template.hasResourceProperties('AWS::Pipes::Pipe', {
      TargetParameters: {
        EcsTaskParameters: Match.objectLike({
          Overrides: Match.objectLike({
            ContainerOverrides: Match.arrayWith([
              Match.objectLike({
                Name: 'supervisor',
                Environment: Match.arrayWith([
                  Match.objectLike({
                    Name: 'SPINLOOP_FACTORY_ATTEMPT_ID',
                    Value: '$.dynamodb.NewImage.attemptId.S',
                  }),
                ]),
              }),
            ]),
          }),
        }),
      },
    });
    template.hasResourceProperties('AWS::ECS::TaskDefinition', {
      ContainerDefinitions: Match.arrayWith([
        Match.objectLike({
          Environment: Match.arrayWith([
            Match.objectLike({
              Name: 'SPINLOOP_FACTORY_ENV_SECRET_ARN',
              Value: 'arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-runtime',
            }),
            Match.objectLike({ Name: 'AWS_REGION', Value: 'us-east-1' }),
            Match.objectLike({ Name: 'SPINLOOP_FACTORY_SUPERVISOR', Value: '1' }),
            Match.objectLike({ Name: 'SPINLOOP_FACTORY_CLUSTER', Value: Match.anyValue() }),
          ]),
        }),
      ]),
    });
    const serialized = JSON.stringify(template.toJSON());
    expect(serialized).not.toContain('GH_TOKEN');
    expect(serialized).not.toContain('SPINLOOP_FACTORY_GATEWAY_TOKEN');
    expect(serialized).not.toContain('test-factory-token');
    expect(serialized).not.toContain('factory-env-secret');
    expect(serialized).not.toContain('gateway-secret');
  });

  it('scopes runtime table and secret access to the factory namespace and ARNs', () => {
    const template = factoryTemplate();
    const serialized = JSON.stringify(template.toJSON());
    expect(serialized).toContain('dynamodb:LeadingKeys');
    expect(serialized).toContain('ForAllValues:StringEquals');
    expect(serialized).not.toContain('dynamodb:Scan');
    expect(serialized).not.toContain('dynamodb:BatchGetItem');
    expect(serialized).not.toContain('dynamodb:TransactWriteItems');
    expect(serialized).toContain('factory-api');
    expect(serialized).toContain('factory-runtime');
    const statements = policyStatements(template);
    expect(
      statements.filter((statement) => actionsOf(statement).includes('dynamodb:Query')),
    ).toHaveLength(2);
    expect(
      statements.filter((statement) => actionsOf(statement).includes('dynamodb:PutItem')),
    ).toHaveLength(2);
    expect(
      statements.filter((statement) => actionsOf(statement).includes('dynamodb:DeleteItem')),
    ).toHaveLength(2);
    const secretReads = statements.filter((statement) =>
      actionsOf(statement).includes('secretsmanager:GetSecretValue'),
    );
    expect(secretReads).toHaveLength(2);
    for (const statement of secretReads) {
      expect(actionsOf(statement)).toEqual(['secretsmanager:GetSecretValue']);
      expect(JSON.stringify(statement.Resource)).not.toContain('"*"');
    }
  });

  it('grants read-only access to shell launch documents', () => {
    const statements = policyStatements(factoryTemplate());
    for (const prefix of ['logs/launches/*', 'workspaces-test/launches/*']) {
      const launch = statements.filter((statement) =>
        JSON.stringify(statement.Resource).includes(prefix),
      );
      expect(
        launch.some(
          (statement) =>
            statement.Effect !== 'Deny' &&
            JSON.stringify(actionsOf(statement)) === JSON.stringify(['s3:GetObject']),
        ),
      ).toBe(true);
      expect(
        launch.some(
          (statement) =>
            statement.Effect === 'Deny' &&
            ['s3:PutObject', 's3:DeleteObject'].every((action) =>
              actionsOf(statement).includes(action),
            ),
        ),
      ).toBe(true);
    }
  });

  it('grants read, write and cleanup on the workspace access probe', () => {
    const statements = policyStatements(factoryTemplate());
    const probe = statements.find((statement) =>
      JSON.stringify(statement.Resource).includes('workspaces-test/.access-probe'),
    );
    expect(probe).toBeDefined();
    if (!probe) {
      return;
    }
    expect(actionsOf(probe)).toEqual(
      expect.arrayContaining(['s3:GetObject', 's3:PutObject', 's3:DeleteObject']),
    );
    expect(
      statements.filter(
        (statement) =>
          actionsOf(statement).includes('s3:ListBucket') && !statement.Condition,
      ),
    ).toHaveLength(0);
  });

  it('grants API completion reads on logs and immutable staging objects only', () => {
    const template = factoryTemplate();
    const apiStatements = rolePolicyStatements(template, 'FactoryApiRole');
    const logRead = apiStatements.find(
      (statement) =>
        actionsOf(statement).includes('s3:GetObject') &&
        JSON.stringify(statement.Resource).includes('logs/*'),
    );
    expect(logRead).toBeDefined();

    const stagingRead = apiStatements.find((statement) =>
      JSON.stringify(statement.Resource).includes('workspaces-test/staging/'),
    );
    expect(stagingRead).toBeDefined();
    expect(actionsOf(stagingRead!)).toEqual(['s3:GetObject']);
    expect(JSON.stringify(stagingRead?.Resource)).toContain(
      'workspaces-test/staging/*/*/*.tar.gz',
    );
    expect(JSON.stringify(stagingRead?.Resource)).not.toContain('workspaces-test/items/');
    expect(JSON.stringify(stagingRead?.Resource)).not.toContain('"*"');

    const workspaceWrites = apiStatements.filter(
      (statement) =>
        JSON.stringify(statement.Resource).includes('factory-workspaces-test') &&
        actionsOf(statement).some(
          (action) => action === 's3:PutObject' || action === 's3:DeleteObject',
        ),
    );
    expect(workspaceWrites).toHaveLength(0);

    // The Fargate supervisor retains its existing item snapshot and probe
    // permissions; the API-only staging read does not broaden that role.
    const supervisorStatements = rolePolicyStatements(
      template,
      'FactorySupervisorTaskRole',
    );
    const itemSnapshot = supervisorStatements.find((statement) =>
      JSON.stringify(statement.Resource).includes('workspaces-test/items/*'),
    );
    expect(actionsOf(itemSnapshot!)).toEqual(['s3:GetObject', 's3:PutObject']);
    const probe = supervisorStatements.find((statement) =>
      JSON.stringify(statement.Resource).includes('workspaces-test/.access-probe'),
    );
    expect(actionsOf(probe!)).toEqual(
      expect.arrayContaining(['s3:GetObject', 's3:PutObject', 's3:DeleteObject']),
    );
  });

  it('scopes supervisor launch reads to attempt launch objects without bucket enumeration', () => {
    const statements = rolePolicyStatements(factoryTemplate(), 'FactorySupervisorTaskRole');
    const launchRead = statements.find((statement) =>
      JSON.stringify(statement.Resource).includes('workspaces-test/attempts/*/launch.json'),
    );
    expect(launchRead).toBeDefined();
    if (!launchRead) {
      return;
    }
    expect(actionsOf(launchRead)).toEqual(['s3:GetObject']);
    expect(JSON.stringify(launchRead.Resource)).not.toContain('items/');
    expect(
      statements.filter(
        (statement) =>
          actionsOf(statement).includes('s3:ListBucket') && !statement.Condition,
      ),
    ).toHaveLength(0);
  });

  it('keeps staged context assets in the config asset without new S3 grants', () => {
    const asset = tempAsset();
    fs.writeFileSync(path.join(asset, 'config', 'context.yaml'), 'repos: []\n');
    fs.writeFileSync(path.join(asset, 'config', 'context-manifest.json'), '{"items":[]}\n');
    fs.mkdirSync(path.join(asset, 'config', 'context-assets', 'repo'), { recursive: true });
    fs.writeFileSync(path.join(asset, 'config', 'context-assets', 'repo', 'README.md'), 'context\n');
    const template = factoryTemplate({ assetPath: asset });

    template.hasResourceProperties('AWS::Lambda::Function', {
      Environment: {
        Variables: Match.objectLike({ SPINLOOP_FACTORY_CONFIG_DIR: '/var/task/config' }),
      },
    });
    for (const statement of policyStatements(template)) {
      expect(JSON.stringify(statement.Resource ?? '')).not.toContain('context-assets');
    }
  });

  it('imports compatible retained state instead of recreating it', () => {
    const streamArn = 'arn:aws:dynamodb:us-east-1:123456789012:table/factory-state-test/stream/2026-01-01T00:00:00.000Z';
    const template = factoryTemplate({
      tableExisting: true,
      tableStreamArn: streamArn,
      logBucketExisting: true,
    });
    expect(Object.keys(template.findResources('AWS::DynamoDB::Table'))).toHaveLength(0);
    expect(Object.keys(template.findResources('AWS::S3::Bucket'))).toHaveLength(0);
    template.hasResourceProperties('AWS::Pipes::Pipe', { Source: streamArn });
  });

  it('synthesizes an empty stack for destroy-only use without deployment inputs', () => {
    const app = new cdk.App();
    const config = loadConfig(app, NO_DOTENV);
    const template = Template.fromStack(
      new FactoryStack(app, 'destroy-factory', {
        config,
        destroyMode: true,
        assetPath: '/does/not/exist/factory.zip',
        supervisorImage: '',
        gatewayUrl: '',
        workspaceBucket: '',
        vpcId: 'vpc-test',
      }),
    );

    template.resourceCountIs('AWS::Lambda::Function', 0);
    template.resourceCountIs('AWS::DynamoDB::Table', 0);
    template.resourceCountIs('AWS::S3::Bucket', 0);
    template.resourceCountIs('AWS::ECS::TaskDefinition', 0);
    template.resourceCountIs('AWS::Pipes::Pipe', 0);
    expect(template.findOutputs('*')).toEqual({});
  });

  it('names the missing deploy inputs', () => {
    expect(() => factoryTemplate({ assetPath: '' })).toThrow(/factoryAsset/);
    expect(() => factoryTemplate({ apiTokenSecretArn: '' })).toThrow(/factoryApiTokenSecretArn/);
    expect(() => factoryTemplate({ runtimeEnvironmentSecretArn: '' })).toThrow(/factoryRuntimeEnvironmentSecretArn/);
    expect(() =>
      factoryTemplate({ supervisorImage: '', supervisorAssetPath: '' }),
    ).toThrow(/factorySupervisorImage/);
    expect(() => factoryTemplate({ gatewayUrl: '' })).toThrow(/factoryGatewayUrl/);
    expect(() => factoryTemplate({ workspaceBucket: '' })).toThrow(/factoryWorkspaceBucket/);
    expect(() => factoryTemplate({ tableExisting: true })).toThrow(/stream ARN/);
    expect(() =>
      factoryTemplate({ logBucketExisting: true, logBucketName: '' }),
    ).toThrow(/stable bucket name/);
    expect(() => factoryTemplate({ vpcId: 'vpc-test' })).toThrow(/factoryPrivateSubnetIds/);
    expect(() =>
      factoryTemplate({ vpcId: 'vpc-test', privateSubnetIds: 'subnet-a' }),
    ).toThrow(/factoryPrivateSubnetAZs/);
  });

  it('allows AgentCore bootstrap without a gateway URL or runtime metadata', () => {
    const template = agentCoreTemplate({ gatewayUrl: '' });
    template.resourceCountIs('AWS::Lambda::Function', 3);
    template.resourceCountIs('AWS::ECS::Cluster', 0);
    const outputs = template.findOutputs('*');
    expect(JSON.stringify(outputs)).toContain('FactoryAgentCoreDispatcherArn');
    expect(JSON.stringify(outputs)).toContain('FactoryAgentCoreRecoveryArn');
    expect(JSON.stringify(outputs)).not.toContain('FactoryClusterName');
  });

  it('provisions an AgentCore Lambda dispatcher with the exact attempt-only input template', () => {
    const runtimeArn = 'arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc';
    const factoryApiSecretArn = 'arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123';
    const template = agentCoreTemplate({
      runtimeArn,
      runtimeQualifier: 'prod',
      runtimeRegion: 'us-east-1',
      runtimeTarget: 'prod',
      factoryApiSecretArn,
      factoryApiUrl: 'https://factory.test',
    });

    template.resourceCountIs('AWS::Lambda::Function', 3);
    template.resourceCountIs('AWS::ECS::Cluster', 0);
    template.resourceCountIs('AWS::ECS::TaskDefinition', 0);
    template.resourceCountIs('AWS::EC2::VPC', 0);
    const functions = Object.values(template.findResources('AWS::Lambda::Function')) as Array<{
      Properties: {
        Runtime: string;
        Architectures: string[];
        Handler: string;
        Code: unknown;
        Environment: { Variables: Record<string, unknown> };
      };
    }>;
    const dispatcher = functions.find((fn) =>
      JSON.stringify(fn).includes('SPINLOOP_FACTORY_AGENTCORE_DISPATCHER'),
    );
    expect(dispatcher).toBeDefined();
    if (!dispatcher) {
      return;
    }
    const api = functions.find((fn) =>
      JSON.stringify(fn).includes('SPINLOOP_FACTORY_LAMBDA'),
    );
    expect(api).toBeDefined();
    expect(dispatcher.Properties.Code).toEqual(api?.Properties.Code);
    template.hasResourceProperties('AWS::SQS::Queue', { SqsManagedSseEnabled: true });
    expect(dispatcher.Properties).toMatchObject({
      Runtime: 'provided.al2',
      Architectures: ['arm64'],
      Handler: 'bootstrap',
    });
    expect(dispatcher.Properties.Environment.Variables).toMatchObject({
      SPINLOOP_FACTORY_AGENTCORE_DISPATCHER: '1',
      SPINLOOP_FACTORY_DISPATCH: 'agentcore',
      SPINLOOP_FACTORY_CONFIG_DIR: '/var/task/config',
      SPINLOOP_FACTORY_RUNTIME_ARN: runtimeArn,
      SPINLOOP_FACTORY_RUNTIME_QUALIFIER: 'prod',
      SPINLOOP_FACTORY_API_SECRET_ARN: factoryApiSecretArn,
      SPINLOOP_FACTORY_API_URL: 'https://factory.test',
    });
    expect(
      JSON.stringify(dispatcher.Properties.Environment.Variables.SPINLOOP_FACTORY_RECOVERY_FUNCTION_ARN),
    ).toContain('FactoryAgentCoreRecoveryFn');
    const recovery = functions.find((fn) =>
      JSON.stringify(fn).includes('SPINLOOP_FACTORY_RECOVERY_LAMBDA'),
    );
    expect(recovery).toBeDefined();
    expect(recovery?.Properties.Environment.Variables.SPINLOOP_FACTORY_RECOVERY_LAMBDA).toBe('1');
    expect(recovery?.Properties.Environment.Variables.SPINLOOP_FACTORY_API_TOKEN_SECRET_ARN).toBeDefined();

    const pipe = Object.values(template.findResources('AWS::Pipes::Pipe'))[0] as {
      Properties: {
        Target: unknown;
        TargetParameters: {
          InputTemplate: string;
          LambdaFunctionParameters: { InvocationType: string };
          EcsTaskParameters?: unknown;
        };
      };
    };
    expect(pipe.Properties.TargetParameters.InputTemplate).toBe(
      '{"attemptId":"<$.dynamodb.NewImage.attemptId.S>"}',
    );
    expect(JSON.parse(pipe.Properties.TargetParameters.InputTemplate)).toEqual({
      attemptId: '<$.dynamodb.NewImage.attemptId.S>',
    });
    expect(pipe.Properties.TargetParameters.LambdaFunctionParameters).toEqual({
      InvocationType: 'REQUEST_RESPONSE',
    });
    expect(pipe.Properties.TargetParameters).not.toHaveProperty('EcsTaskParameters');
    expect(JSON.stringify(pipe.Properties.Target)).toContain('FactoryAgentCoreDispatcherFn');
  });

  it('admits running dispatch and pending abort-control AgentCore rows while retaining Fargate pending legacy rows', () => {
    const agentCorePattern = pipePattern(agentCoreTemplate());
    expect(
      matchesEventPattern(
        agentCorePattern,
        streamEvent('outbox#attempt', true, 'nightly', 'INSERT', 'running', true),
      ),
    ).toBe(true);
    expect(
      matchesEventPattern(
        agentCorePattern,
        streamEvent('outbox#abort-control', true, 'nightly', 'INSERT', 'pending', true, 'abort'),
      ),
    ).toBe(true);
    expect(
      matchesEventPattern(
        agentCorePattern,
        streamEvent('outbox#pending', true, 'nightly', 'INSERT', 'pending', true),
      ),
    ).toBe(false);
    expect(
      matchesEventPattern(
        agentCorePattern,
        streamEvent('outbox#running-abort', true, 'nightly', 'MODIFY', 'running', true, 'abort'),
      ),
    ).toBe(false);
    expect(
      matchesEventPattern(
        agentCorePattern,
        streamEvent('outbox#done-abort', true, 'nightly', 'MODIFY', 'done', true, 'abort'),
      ),
    ).toBe(false);
    expect(
      matchesEventPattern(
        agentCorePattern,
        streamEvent('outbox#legacy', true, 'nightly', 'INSERT', 'running', false),
      ),
    ).toBe(false);
    expect(
      matchesEventPattern(
        agentCorePattern,
        streamEvent('outbox#missing-async', true, 'nightly', 'INSERT', 'running'),
      ),
    ).toBe(false);
    expect(
      matchesEventPattern(
        agentCorePattern,
        streamEvent('outbox#done', true, 'nightly', 'MODIFY', 'done', true),
      ),
    ).toBe(false);

    const fargatePattern = pipePattern(factoryTemplate());
    expect(
      matchesEventPattern(
        fargatePattern,
        streamEvent('outbox#legacy', true, 'nightly', 'INSERT', 'pending', false),
      ),
    ).toBe(true);
    expect(
      matchesEventPattern(
        fargatePattern,
        streamEvent('outbox#legacy-absent', true, 'nightly', 'INSERT', 'pending'),
      ),
    ).toBe(true);
    expect(
      matchesEventPattern(
        fargatePattern,
        streamEvent('outbox#async', true, 'nightly', 'INSERT', 'pending', true),
      ),
    ).toBe(false);
    expect(
      matchesEventPattern(
        fargatePattern,
        streamEvent('outbox#running', true, 'nightly', 'MODIFY', 'running', false),
      ),
    ).toBe(false);
  });

  it('scopes AgentCore pipe and dispatcher IAM to exact resources', () => {
    const runtimeArn = 'arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc';
    const factoryApiSecretArn = 'arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123';
    const template = agentCoreTemplate({
      runtimeArn,
      runtimeQualifier: 'prod',
      factoryApiSecretArn,
    });

    const pipeStatements = rolePolicyStatements(template, 'FactoryPipeRole');
    const invoke = pipeStatements.find((statement) =>
      actionsOf(statement).includes('lambda:InvokeFunction'),
    );
    expect(invoke).toBeDefined();
    expect(actionsOf(invoke!)).toEqual(['lambda:InvokeFunction']);
    expect(JSON.stringify(invoke?.Resource)).toContain('FactoryAgentCoreDispatcherFn');
    expect(JSON.stringify(invoke?.Resource)).not.toContain('"*"');
    expect(
      pipeStatements.some((statement) =>
        actionsOf(statement).some((action) => action === 'ecs:RunTask' || action === 'iam:PassRole'),
      ),
    ).toBe(false);

    const dispatcherStatements = rolePolicyStatements(
      template,
      'FactoryAgentCoreDispatcherRole',
    );
    const table = dispatcherStatements.find((statement) =>
      actionsOf(statement).includes('dynamodb:GetItem'),
    );
    expect(table).toBeDefined();
    expect(actionsOf(table!)).toEqual([
      'dynamodb:GetItem',
      'dynamodb:Query',
      'dynamodb:PutItem',
      'dynamodb:DeleteItem',
      'dynamodb:ConditionCheckItem',
    ]);
    expect(actionsOf(table!)).not.toContain('dynamodb:UpdateItem');
    expect(actionsOf(table!)).not.toContain('dynamodb:TransactWriteItems');
    expect(table?.Condition).toEqual({
      'ForAllValues:StringEquals': { 'dynamodb:LeadingKeys': 'nightly' },
      Null: { 'dynamodb:LeadingKeys': 'false' },
    });
    const apiStatements = rolePolicyStatements(template, 'FactoryApiRole');
    const attemptSecret = apiStatements.find(
      (statement) =>
        JSON.stringify(statement.Resource).includes(factoryApiSecretArn) &&
        actionsOf(statement).includes('secretsmanager:DescribeSecret'),
    );
    expect(attemptSecret).toBeDefined();
    expect(actionsOf(attemptSecret!)).toEqual([
      'secretsmanager:GetSecretValue',
      'secretsmanager:DescribeSecret',
    ]);
    expect(
      dispatcherStatements.some((statement) =>
        actionsOf(statement).includes('secretsmanager:GetSecretValue'),
      ),
    ).toBe(false);
    const agentCore = dispatcherStatements.find((statement) =>
      actionsOf(statement).includes('bedrock-agentcore:InvokeAgentRuntime'),
    );
    expect(agentCore).toBeDefined();
    expect(actionsOf(agentCore!)).toEqual([
      'bedrock-agentcore:InvokeAgentRuntime',
      'bedrock-agentcore:StopRuntimeSession',
    ]);
    expect(agentCore?.Resource).toEqual([
      runtimeArn,
      `${runtimeArn}/runtime-endpoint/prod`,
    ]);
    const recoveryInvoke = dispatcherStatements.find((statement) =>
      actionsOf(statement).includes('lambda:InvokeFunction'),
    );
    expect(recoveryInvoke).toBeDefined();
    expect(JSON.stringify(recoveryInvoke?.Resource)).toContain('FactoryAgentCoreRecoveryFn');
    const bundleWrite = dispatcherStatements.find((statement) =>
      actionsOf(statement).includes('s3:PutObject'),
    );
    expect(bundleWrite).toBeDefined();
    expect(actionsOf(bundleWrite!)).toEqual(['s3:PutObject']);
    expect(JSON.stringify(bundleWrite?.Resource)).toContain(
      'workspaces-test/attempts/*/context.tar.gz',
    );
    expect(
      dispatcherStatements.filter((statement) =>
        actionsOf(statement).some((action) => action.startsWith('s3:')),
      ),
    ).toHaveLength(1);
  });

  it('bootstraps AgentCore without runtime metadata and fails closed on wildcard metadata', () => {
    const template = agentCoreTemplate();
    const dispatcherStatements = rolePolicyStatements(
      template,
      'FactoryAgentCoreDispatcherRole',
    );
    expect(
      dispatcherStatements.some((statement) =>
        actionsOf(statement).some((action) => action.startsWith('bedrock-agentcore:')),
      ),
    ).toBe(false);
    expect(() => agentCoreTemplate({ runtimeArn: '*' })).toThrow(/runtime ARN must be exact/);
    expect(() => agentCoreTemplate({ factoryApiSecretArn: '*' })).toThrow(
      /factory API secret ARN must be exact/,
    );
    expect(() =>
      agentCoreTemplate({
        runtimeArn:
          'arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-?',
      }),
    ).toThrow(/runtime ARN must be exact/);
    expect(() =>
      agentCoreTemplate({ factoryApiSecretArn: 'raw-token-value' }),
    ).toThrow(/factory API secret ARN/);
    expect(() =>
      factoryTemplate({ apiTokenSecretArn: 'raw-token-value' }),
    ).toThrow(/API token secret ARN/);
    expect(() => factoryTemplate({ workspacePrefix: 'team/*' })).toThrow(
      /workspace prefix.*wildcard/,
    );
    expect(() => factoryTemplate({ logPrefix: 'logs/?' })).toThrow(
      /log prefix.*wildcard/,
    );
  });
});
