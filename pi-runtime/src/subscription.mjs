import { createHash } from 'node:crypto';
import { assertStoredAccount } from './accounts.mjs';
import { parseRecord } from './framing.mjs';

export const subscriptionProvider = 'openai-codex';
export const subscriptionAPI = 'openai-codex-responses';
export const subscriptionBase = 'https://chatgpt.com/backend-api';
const catalogURL = `${subscriptionBase}/codex/models?client_version=0.159.2`;
const responsesURL = `${subscriptionBase}/codex/responses`;
const catalogLimit = 2 * 1024 * 1024;
const efforts = ['low', 'medium', 'high', 'xhigh', 'max'];
const programs = ['daybreak_blue', 'daybreak_red'];
const unavailableMessage = 'Pi subscription capability unavailable for the selected model and effort';
const unavailable = () => new Error(unavailableMessage);

export class SubscriptionCapabilityDenied extends Error {
  constructor() { super(unavailableMessage); }
}

export function subscriptionMode(settings) {
  if (!Object.hasOwn(settings, 'Subscription')) return;
  if (settings.Provider !== subscriptionProvider || !['standard', 'daybreak'].includes(settings.Subscription)) throw unavailable();
  return settings.Subscription;
}

export function assertSubscriptionModel(model, name, effort) {
  if (model?.provider !== subscriptionProvider || model.api !== subscriptionAPI || model.baseUrl !== subscriptionBase
    || model.id !== name || model.reasoning !== true || model.thinkingLevelMap?.[effort] !== effort) throw unavailable();
}

function subscriptionRequirements(settings, requirements) {
  const own = {Model: settings.Model, Thinking: settings.Thinking};
  if (requirements === undefined) return [own];
  if (!Array.isArray(requirements) || requirements.length < 1 || requirements.length > 16) throw unavailable();
  const seen = new Set();
  for (const pair of requirements) {
    if (!pair || Object.keys(pair).sort().join(',') !== 'Model,Thinking' || typeof pair.Model !== 'string'
      || !/^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$/.test(pair.Model) || !efforts.includes(pair.Thinking)) throw unavailable();
    const key = `${pair.Model}:${pair.Thinking}`;
    if (seen.has(key)) throw unavailable();
    seen.add(key);
  }
  if (!seen.has(`${own.Model}:${own.Thinking}`)) throw unavailable();
  return requirements.map(pair => ({...pair}));
}

async function catalogBody(response) {
  if (!response.ok || !response.body) {
    await response.body?.cancel();
    throw unavailable();
  }
  const reader = response.body.getReader(), chunks = [];
  let length = 0;
  try {
    for (;;) {
      const {done, value} = await reader.read();
      if (done) break;
      length += value.length;
      if (length > catalogLimit) throw unavailable();
      chunks.push(value);
    }
  } finally { await reader.cancel(); }
  const text = new TextDecoder('utf-8', {fatal: true}).decode(Buffer.concat(chunks, length));
  const root = JSON.parse(text);
  const {models} = parseRecord(text, Object.keys(root), catalogLimit);
  if (!Array.isArray(models) || models.length > 4096 || models.some(row =>
    typeof row?.slug !== 'string' || !row.slug || typeof row.visibility !== 'string' || !row.visibility)) throw unavailable();
  return models;
}

function advertisedProgram(models, model, effort, mode) {
  const rows = models.filter(row => row?.slug === model && row.visibility === 'list');
  if (!rows.length) return null;
  if (rows.length !== 1) throw unavailable();
  const row = rows[0], supported = row.supported_reasoning_levels ?? row.metadata?.supported_reasoning_levels;
  if (!Array.isArray(supported) || supported.length > 32 || supported.some(entry => typeof entry?.effort !== 'string' || !entry.effort)) throw unavailable();
  const supportsEffort = supported.some(entry => entry.effort === effort);
  if (mode === 'standard') return supportsEffort ? undefined : null;
  const access = row.available_access_programs;
  const advertised = access?.cyber;
  if (access !== undefined && (!access || typeof access !== 'object' || Array.isArray(access)) ||
    advertised !== undefined && (!Array.isArray(advertised) || advertised.some(name => typeof name !== 'string'))) throw unavailable();
  return supportsEffort && advertised ? programs.find(name => advertised.includes(name)) ?? null : null;
}

// The same bearer is held in memory only for this check and the SDK dispatch.
// A fresh resolve on every request follows Pi's own OAuth locking and rotation.
async function resolveSubscription(runtime, signal, expectedProof) {
  try {
    assertStoredAccount(runtime, subscriptionProvider);
    if (runtime.getProvider(subscriptionProvider)?.auth.oauth?.isSubscription !== true) throw unavailable();
    const resolved = await runtime.getAuth(subscriptionProvider, {signal});
    const apiKey = resolved?.auth.apiKey;
    if (resolved?.source !== 'OAuth' || typeof apiKey !== 'string' || apiKey.length > 32768) throw unavailable();
    const parts = apiKey.split('.');
    if (parts.length !== 3 || parts.some(part => !part || /[^A-Za-z0-9_-]/.test(part))) throw unavailable();
    const bytes = Buffer.from(parts[1], 'base64url');
    if (bytes.toString('base64url') !== parts[1]) throw unavailable();
    const claimsText = new TextDecoder('utf-8', {fatal: true, ignoreBOM: true}).decode(bytes);
    const claims = parseRecord(claimsText, Object.keys(JSON.parse(claimsText)), 32768);
    const account = claims?.['https://api.openai.com/auth']?.chatgpt_account_id;
    if (typeof account !== 'string' || !account.length || account.length > 128 || /[^A-Za-z0-9_-]/.test(account)) throw unavailable();
    const proof = createHash('sha256').update('dev-workspace/pi-subscription-account/v1\0').update(account).digest('hex');
    if (proof !== expectedProof) throw unavailable();
    return {apiKey, account};
  } catch { throw unavailable(); }
}

async function qualify(runtime, mode, pairs, selected, signal, expectedProof) {
  const deadline = AbortSignal.timeout(8000);
  const bounded = signal ? AbortSignal.any([signal, deadline]) : deadline;
  try {
    const {apiKey, account} = await resolveSubscription(runtime, bounded, expectedProof);
    bounded.throwIfAborted();
    const response = await fetch(catalogURL, {redirect: 'error', signal: bounded, headers: {
      accept: 'application/json', authorization: `Bearer ${apiKey}`, 'chatgpt-account-id': account,
      originator: 'pi',
    }});
    const models = await catalogBody(response);
    bounded.throwIfAborted();
    let denied = false;
    for (const pair of pairs) {
      if ((pair.Model !== selected.Model || pair.Thinking !== selected.Thinking)
        && advertisedProgram(models, pair.Model, pair.Thinking, mode) === null) denied = true;
    }
    const program = advertisedProgram(models, selected.Model, selected.Thinking, mode);
    if (denied || program === null) throw new SubscriptionCapabilityDenied();
    return {account, apiKey, program};
  } catch (error) {
    if (error instanceof SubscriptionCapabilityDenied && !bounded.aborted) throw error;
    throw unavailable();
  }
}

export async function prepareSubscription(runtime, settings, requirements, expectedProof) {
  const mode = subscriptionMode(settings);
  if (!mode) {
    if (requirements !== undefined || expectedProof !== undefined) throw unavailable();
    return;
  }
  if (typeof expectedProof !== 'string' || expectedProof.length !== 64 || !/^[0-9a-f]{64}$/.test(expectedProof)) throw unavailable();
  const pairs = subscriptionRequirements(settings, requirements);
  for (const pair of pairs) assertSubscriptionModel(runtime.getModel(subscriptionProvider, pair.Model), pair.Model, pair.Thinking);
  await qualify(runtime, mode, pairs, settings, undefined, expectedProof);
  let first = true;
  return (sdkStream, currentSettings, hold) => async (model, context, options) => {
    const signal = options?.signal;
    const refuse = () => {
      if (!signal?.aborted) hold();
      throw unavailable();
    };
    let selected, account, apiKey, program;
    try {
      selected = currentSettings();
      assertSubscriptionModel(model, selected.Model, selected.Thinking);
      if (options?.reasoning !== selected.Thinking) throw unavailable();
      ({account, apiKey, program} = await qualify(runtime, mode, first ? pairs : [], selected, signal, expectedProof));
    } catch { refuse(); }
    return sdkStream(model, context, {
      ...options, apiKey, transport: 'sse', maxRetries: 0,
      fetch: (url, request) => {
        const headers = new Headers(request.headers);
        if (url !== responsesURL || headers.get('authorization') !== `Bearer ${apiKey}`
          || headers.get('chatgpt-account-id') !== account) refuse();
        return fetch(url, {...request, redirect: 'error'});
      },
      // A pooled WebSocket can still carry an earlier bearer's handshake.
      // The pinned SSE adapter awaits this callback before opening transport.
      onPayload: async (body, target) => {
        try {
          assertSubscriptionModel(target, selected.Model, selected.Thinking);
          const payload = (await options?.onPayload?.(body, target)) ?? body;
          if (payload?.model !== selected.Model || payload.reasoning?.effort !== selected.Thinking
            || Object.hasOwn(payload, 'access_programs')) throw unavailable();
          const bounded = AbortSignal.timeout(8000);
          const current = await resolveSubscription(runtime, signal ? AbortSignal.any([signal, bounded]) : bounded, expectedProof);
          if (current.apiKey !== apiKey || current.account !== account) throw unavailable();
          signal?.throwIfAborted();
          first = false;
          // Unlike the gateway adapter, the pinned Codex serializer defaults
          // parallel_tool_calls to true even for the admitted physical models.
          return {...payload, parallel_tool_calls: false, ...(program ? {access_programs: {cyber: program}} : {})};
        } catch { refuse(); }
      },
    });
  };
}
