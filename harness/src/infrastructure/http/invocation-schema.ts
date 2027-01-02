// spinloop-managed by spinloop runtime deploy.
import { z } from 'zod';
import type { AttemptInput } from '../../domain/attempt.js';

export const invocationSchema = z.object({
  attemptId: z.string().min(1),
  claim: z.string().min(1),
  prompt: z.string().min(1).optional(),
  run: z.string().min(1).optional(),
  instructions: z.never().optional(),
  workflow: z.string().optional(),
  step: z.string().optional(),
  stepIndex: z.number().int().positive().optional(),
  stepCount: z.number().int().positive().optional(),
  // Trusted control-plane compatibility fields. Deployment environment values
  // take precedence; these are not independently authenticated config sources.
  factoryApiUrl: z.string().optional(),
  factoryApiSecretArn: z.string().optional(),
  factoryApiSecretVersion: z.string().optional(),
  itemId: z.string().min(1).refine((id) => id !== '.' && id !== '..' && !id.includes('/') && !id.includes('\\')).optional(),
  logKey: z.string().min(1).optional(),
  sessionId: z.string().optional(),
  workspaceBucket: z.string().optional(),
  workspacePrefix: z.string().optional(),
  workspaceExcludes: z.array(z.string().min(1)).optional(),
  // Context coordinates are locations and digests, never credentials or inline
  // repository contents. They are optional so older invocations stay valid.
  contextBundle: z.string().min(1).optional(),
  contextHash: z.string().min(1).optional(),
  contextManifestHash: z.string().min(1).optional(),
  logBucket: z.string().optional(),
  logPrefix: z.string().optional(),
  stagedWorkspaceLocation: z.string().optional(),
  maxIterations: z.number().int().positive().optional(),
  maxTokens: z.number().int().positive().optional(),
  timeoutSeconds: z.number().int().positive().optional(),
}).passthrough().refine((value) => (value.prompt !== undefined) !== (value.run !== undefined), {
  message: 'exactly one of prompt or run is required',
}).superRefine((input, context) => {
  if (input.contextBundle && !input.contextHash) {
    context.addIssue({ code: 'custom', path: ['contextHash'], message: 'contextHash is required with contextBundle' });
  }
  if (!input.contextBundle && input.contextHash) {
    context.addIssue({ code: 'custom', path: ['contextBundle'], message: 'contextBundle is required with contextHash' });
  }
  if (!input.contextBundle && input.contextManifestHash) {
    context.addIssue({ code: 'custom', path: ['contextBundle'], message: 'contextBundle is required with contextManifestHash' });
  }
});

// Zod validates the untrusted HTTP payload at this boundary. The resulting
// value is the application's AttemptInput contract.
export function parseInvocation(body: string): AttemptInput {
  return invocationSchema.parse(JSON.parse(body)) as AttemptInput;
}
