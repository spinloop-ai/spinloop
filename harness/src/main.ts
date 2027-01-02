// spinloop-managed by spinloop runtime deploy.
// Composition root: wire infrastructure adapters to the application use case,
// then expose the HTTP adapter. Attempt and request logic live in their layers.
import { AttemptExecutor } from './application/attempt-execution.js';
import { runAgent } from './agent.js';
import { clearFactoryApiCredential, completeAttempt, factoryApiCredential, heartbeatAttempt, startAttempt, writeAttemptLog } from './completion.js';
import { ActiveAttemptRegistry } from './domain/active-attempts.js';
import { createRuntimeServer } from './infrastructure/http/server.js';
import { canonicalJSON, canonicalOutcome, invocationTimeoutSignal, redactCredentials } from './invocation.js';
import { runShell } from './shell.js';
import { isAmbiguousWorkspaceUpload, prepareWorkspace, stagingWorkspaceLocation } from './workspace.js';

const activeAttempts = new ActiveAttemptRegistry();
const executor = new AttemptExecutor({
  factory: {
    start: (input, signal) => startAttempt(input, undefined, signal),
    heartbeat: heartbeatAttempt,
    credential: factoryApiCredential,
    clearCredential: clearFactoryApiCredential,
    writeLog: writeAttemptLog,
    complete: completeAttempt,
  },
  workspace: {
    prepare: prepareWorkspace,
    isAmbiguousUpload: isAmbiguousWorkspaceUpload,
    stagingLocation: stagingWorkspaceLocation,
  },
  agent: { run: runAgent },
  shell: { run: runShell },
  policy: {
    invocationSignal: invocationTimeoutSignal,
    canonicalOutcome,
    canonicalJSON,
    redact: (error, credential) => redactCredentials(error, credential),
  },
}, activeAttempts);

const server = createRuntimeServer(executor, activeAttempts);
const port = Number(process.env.PORT || 8080);
server.listen(port, '0.0.0.0');

// Preserve the schema export for callers of the original entrypoint.
export { invocationSchema } from './infrastructure/http/invocation-schema.js';
