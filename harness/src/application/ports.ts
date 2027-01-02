// spinloop-managed by spinloop runtime deploy.
import type {
  AttemptInput,
  AttemptOutcome,
  AttemptStartDecision,
  PreparedWorkspace,
  WorkspacePointer,
} from '../domain/attempt.js';

// Ports are the application layer's boundary to infrastructure. The HTTP
// adapter and composition root wire these interfaces to the concrete adapters.
export interface FactoryAttemptPort {
  start(input: AttemptInput, signal?: AbortSignal): Promise<AttemptStartDecision>;
  heartbeat(input: AttemptInput, credential: string | undefined, signal?: AbortSignal): Promise<void>;
  credential(input: AttemptInput, signal?: AbortSignal): Promise<string>;
  clearCredential(attemptId: string): void;
  writeLog(
    input: AttemptInput,
    status: 'staged' | 'succeeded' | 'failed',
    transcript: string,
    result: string,
    signal?: AbortSignal,
  ): Promise<string>;
  complete(
    input: AttemptInput,
    status: 'succeeded' | 'failed',
    result: string,
    logLocation: string,
    credential: string | undefined,
    signal?: AbortSignal,
  ): Promise<void>;
}

export interface WorkspacePort {
  prepare(input: AttemptInput, signal?: AbortSignal, pointer?: WorkspacePointer): Promise<PreparedWorkspace>;
  isAmbiguousUpload(error: unknown): boolean;
  stagingLocation(input: AttemptInput): string;
}

export interface AgentPort {
  run(input: AttemptInput, workspaceDir: string, signal?: AbortSignal): Promise<AttemptOutcome>;
}

export interface ShellPort {
  run(
    input: AttemptInput,
    workspaceDir: string,
    signal?: AbortSignal,
    onOutput?: (output: string) => Promise<void>,
    workspaceParentDir?: string,
  ): Promise<AttemptOutcome>;
}

export interface ExecutionPolicyPort {
  invocationSignal(input: AttemptInput): AbortSignal | undefined;
  canonicalOutcome(result: string, transcript: string): AttemptOutcome;
  canonicalJSON(value: unknown): string;
  redact(error: unknown, credential?: string): string;
}

export interface AttemptExecution {
  execute(input: AttemptInput): Promise<void>;
}

export interface AttemptExecutionPorts {
  factory: FactoryAttemptPort;
  workspace: WorkspacePort;
  agent: AgentPort;
  shell: ShellPort;
  policy: ExecutionPolicyPort;
}
