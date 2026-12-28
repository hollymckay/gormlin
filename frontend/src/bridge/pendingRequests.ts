import { HostChannelPostError } from './hostChannel';
import { failure, isObject, stringValue, type BridgeFailure } from './clientTypes';
import { Schema } from './schemas';
import type { FlatEnvelope, Transport } from './transport';

type Entry = {
  schemas: readonly string[];
  schemaVersion: string;
  commandId?: string;
  messageId?: string;
  submissionStarted: boolean;
  resolve(value: unknown): void;
  reject(reason: BridgeFailure): void;
  timer?: ReturnType<typeof setTimeout>;
};
type Settlement = { value: unknown } | { error: BridgeFailure; unsent?: boolean };

export function createPendingRequests(transport: Transport) {
  const entries = new Map<string, Entry>();
  function settle(id: string, result: Settlement): void {
    const entry = entries.get(id);
    if (!entry) return;
    entries.delete(id);
    if (entry.timer !== undefined) clearTimeout(entry.timer);
    if ('error' in result) entry.reject({ ...result.error, delivery: result.unsent ? 'unsent' : 'uncertain' });
    else entry.resolve(result.value);
  }
  function request(env: FlatEnvelope, schemas: readonly string[], deadline: number | undefined): Promise<unknown> {
    const message = env.schema_version === Schema.MessageSend && isObject(env.payload) ? env.payload : undefined;
    return new Promise((resolve, reject) => {
      const entry: Entry = { schemas, schemaVersion: env.schema_version, submissionStarted: false, resolve, reject,
        commandId: stringValue(message?.command_id), messageId: stringValue(message?.message_id) };
      entries.set(env.correlation_id, entry);
      if (deadline !== undefined) entry.timer = setTimeout(() => settle(env.correlation_id, {
        error: failure('reply-timeout', env.schema_version, env.correlation_id, 'No correlated host reply arrived before the deadline.'),
      }), deadline);
      try {
        const state = transport.state();
        if (state.state === 'no-host') {
          settle(env.correlation_id, { unsent: true, error: failure('no-host', env.schema_version, env.correlation_id, state.reason) });
          return;
        }
        const connection = transport.connection?.();
        if (connection !== undefined && connection.phase !== 'open') {
          settle(env.correlation_id, { unsent: true, error: failure('disconnected', env.schema_version, env.correlation_id,
            connection.cause ?? 'The host connection is not open yet.') });
          return;
        }
        // A synchronous disconnect or throw during send can follow a host effect.
        entry.submissionStarted = true;
        const sent = transport.send(env);
        if (!sent.ok) settle(env.correlation_id, { unsent: sent.delivery === 'unsent',
          error: failure(sent.code, env.schema_version, env.correlation_id, sent.cause) });
      } catch (cause) {
        settle(env.correlation_id, { unsent: !entry.submissionStarted || cause instanceof HostChannelPostError && cause.delivery === 'unsent',
          error: failure('send-threw', env.schema_version, env.correlation_id, 'The host transport threw while submitting the request.', cause) });
      }
    });
  }
  function accepted(id: string, payload: unknown): void {
    const entry = entries.get(id);
    if (!entry) return;
    if (!isObject(payload) || !stringValue(payload.operation_id)
      || payload.command_id !== entry.commandId || payload.message_id !== entry.messageId
      || entry.schemaVersion !== Schema.MessageSend || !entry.schemas.includes(Schema.MessageAccepted)) {
      settle(id, { error: failure('malformed-reply', Schema.MessageAccepted, id, 'The accepted event does not match the request identity.') });
      return;
    }
    settle(id, { value: payload });
  }
  return { request, settle, accepted,
    get: (id: string) => entries.get(id), has: (id: string) => entries.has(id),
    disconnect(cause: string): void {
      for (const [id, entry] of [...entries]) settle(id, { unsent: !entry.submissionStarted,
        error: failure('disconnected', entry.schemaVersion, id, cause) });
    },
  };
}
