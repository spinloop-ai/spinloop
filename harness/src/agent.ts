// spinloop-managed by spinloop runtime deploy.
import { Agent } from '@strands-agents/sdk';
import type { AttemptInput } from './domain/attempt.js';
import { loadModel } from './model/load.js';
import { canonicalJSON, effectiveTimeoutSeconds, redactCredentials } from './invocation.js';
import { withinSignal } from './domain/signals.js';
import { agentSkillSystemPrompt, createAgentSkillsPlugin, createWorkspaceTools, loadAgentSkills } from './workspace.js';
import { configNumber, systemPrompt } from './config.js';

export async function runAgent(input: AttemptInput, workspaceDir?: string, parentSignal?: AbortSignal): Promise<{ result: string; transcript: string }> {
  const prompt = input.prompt;
  if (prompt === undefined || input.run !== undefined) throw new Error('exactly one of prompt or run is required');
  // Validate and load every discovered skill before model/agent startup. A
  // malformed skill therefore fails the attempt instead of being silently
  // skipped or invoked without its instructions.
  const skills = workspaceDir ? await loadAgentSkills(workspaceDir, parentSignal) : [];
  const skillsPlugin = await createAgentSkillsPlugin(skills);
  const model = await withinSignal(loadModel(parentSignal), parentSignal);
  const tools = createWorkspaceTools(workspaceDir || '', parentSignal);
  const agent = new Agent({
    model,
    systemPrompt: systemPrompt() + agentSkillSystemPrompt(skills),
    tools,
    ...(skillsPlugin ? { plugins: [skillsPlugin] } : {}),
    printer: false,
  });
  const maxIterations = input.maxIterations ?? configNumber('SPINLOOP_MAX_ITERATIONS', 'maxIterations');
  const maxTokens = input.maxTokens ?? configNumber('SPINLOOP_MAX_TOKENS', 'maxTokens');
  const timeoutSeconds = effectiveTimeoutSeconds(input);
  // Combine the agent-loop fallback with the session signal. The invocation
  // signal itself is payload-only; the environment fallback applies here.
  const timeoutSignal = timeoutSeconds === undefined ? undefined : AbortSignal.timeout(timeoutSeconds * 1000);
  const cancelSignal = timeoutSignal ?
    (parentSignal ? AbortSignal.any([parentSignal, timeoutSignal]) : timeoutSignal) : parentSignal;
  const invocation = agent.invoke(prompt, {
    limits: {
      ...(maxIterations ? { turns: maxIterations } : {}),
      ...(maxTokens ? { outputTokens: maxTokens } : {}),
    },
    ...(cancelSignal ? { cancelSignal } : {}),
  });
  // The SDK receives the cancellation signal; the race also bounds SDKs that
  // do not propagate it through every model/tool request.
  const result = await withinSignal(invocation, cancelSignal);
  if (result.stopReason !== 'endTurn' && result.stopReason !== 'stopSequence') {
    throw new Error('agent stopped before completion: ' + result.stopReason);
  }
  return {
    result: redactCredentials(result.toString()),
    transcript: canonicalJSON(result.toJSON()),
  };
}
