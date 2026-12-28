import { useCallback, useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { acrossEveryDrop, commandAcrossDrops, HostRestarted } from '../bridge/acrossDrops';
import type { APIKeyConnectReply, APIKeyConnectCommand, APIKeyProvider } from '../bridge/generated/providers.gen';
import { connectionCancelLine } from '../bridge/providerConnectionCancel';
export type APIKeyMetadata = Omit<APIKeyConnectCommand, 'secret'>;
export type APIKeyStatus = 'idle' | 'connecting' | 'connected' | 'interrupted' | 'failed';
type KeyRecord = {
    request: APIKeyMetadata;
    status: APIKeyStatus;
    reply?: APIKeyConnectReply;
    error?: string;
};
type Records = Partial<Record<APIKeyProvider, KeyRecord>>;
/** The host's own sentence: a refusal comes as an object with a message, not as an Error. */
const messageOf = (error: unknown): string => {
    const message = error && typeof error === 'object' ? (error as { readonly message?: unknown }).message : undefined;
    return typeof message === 'string' && message !== '' ? message : 'Provider connection was not confirmed.';
};
const unknownOutcome = (value: unknown) => {
    const error = value && typeof value === 'object' ? value as Record<string, unknown> : {};
    const nested = error.underlying_cause && typeof error.underlying_cause === 'object' ? error.underlying_cause as Record<string, unknown> : {};
    if (typeof nested.type === 'string' && /commit_pending|unconfirmed|readback_unavailable|reconcile/.test(nested.type))
        return true;
    return !(typeof error.code === 'string' && error.code.startsWith('ERR-')
        && !['ERR-HOST-STARTING', 'ERR-ROUTE-UNAVAILABLE'].includes(error.code));
};
/**
 * Exact Connect intent and pasted secret live only in this mounted setup session. One attempt per press: a connect that
 * the host did not confirm is a failure with its cause (the cause also goes to the log as provider.key_connect_unconfirmed),
 * and pressing Connect again is a new command for the same account. A dropped connection is not a failure: the same command
 * goes out again on the next one, and the host runs it once.
 */
export function useOnboardingAPIKeys(client: Pick<HostClient, 'connectOnboardingAPIKey' | 'cancelOnboardingAPIKey' | 'uiEvent'>, freshSetup = false) {
    const [values, setValues] = useState<Partial<Record<APIKeyProvider, string>>>({});
    const [records, setRecords] = useState<Records>({});
    const valuesRef = useRef(values), recordsRef = useRef(records), generation = useRef(0);
    const inFlight = useRef(new Set<APIKeyProvider>()), attempts = useRef(new Map<APIKeyProvider, AbortController>()); // aborted: the person cancelled, or left
    const publish = useCallback((next: Records) => {
        recordsRef.current = next;
        setRecords(next);
    }, []);
    useEffect(() => {
        generation.current++;
        valuesRef.current = {};
        setValues({});
        publish({});
        inFlight.current.clear();
        attempts.current.clear();
        return () => {
            generation.current++;
            for (const provider of inFlight.current) {
                attempts.current.get(provider)?.abort();
                const id = recordsRef.current[provider]?.request.command_id;
                if (id)
                    void acrossEveryDrop(() => client.cancelOnboardingAPIKey(id)).catch(() => undefined);
            }
            valuesRef.current = {};
            recordsRef.current = {};
        };
    }, [client, freshSetup, publish]);
    const setValue = useCallback((provider: APIKeyProvider, value: string) => {
        if (inFlight.current.has(provider))
            return;
        if (valuesRef.current[provider] !== value) {
            const next = {
                ...recordsRef.current
            };
            delete next[provider];
            publish(next);
        }
        valuesRef.current = {
            ...valuesRef.current, [provider]: value
        };
        setValues(valuesRef.current);
    }, [publish]);
    const connectKey = useCallback(async (provider: APIKeyProvider, metadata: APIKeyMetadata) => {
        const secret = valuesRef.current[provider];
        if (!secret || inFlight.current.has(provider))
            throw new Error('Enter a key before connecting this account.');
        const epoch = generation.current, request = recordsRef.current[provider]?.request ?? metadata;
        const again = { ...request, command_id: crypto.randomUUID() }; // what another press sends once the host has answered this one
        const attempt = new AbortController();
        attempts.current.set(provider, attempt);
        inFlight.current.add(provider);
        try {
            if (generation.current === epoch) {
                publish({
                    ...recordsRef.current, [provider]: {
                        request, status: 'connecting'
                    }
                });
                try {
                    const reply = await commandAcrossDrops(freshSetup ? 'Continue' : 'Connect', () => client.connectOnboardingAPIKey({
                        ...request, secret
                    }), attempt.signal);
                    if (generation.current !== epoch)
                        throw new Error('Connection observation ended.');
                    if (reply.status === 'failed') {
                        publish({
                            ...recordsRef.current, [provider]: {
                                request: again, reply, status: 'failed', error: reply.cause
                            }
                        });
                        throw Object.assign(new Error(reply.cause ?? 'Provider rejected this key.'), {
                            code: 'ERR-CREDENTIAL-REJECTED'
                        });
                    }
                    publish({
                        ...recordsRef.current, [provider]: {
                            request, reply, status: 'connected'
                        }
                    });
                    valuesRef.current = {
                        ...valuesRef.current, [provider]: ''
                    };
                    setValues(valuesRef.current);
                    return reply;
                }
                catch (cause) {
                    if (generation.current !== epoch)
                        throw cause;
                    if (attempt.signal.aborted || !unknownOutcome(cause)) {
                        publish({
                            ...recordsRef.current, [provider]: {
                                request: again,
                                status: attempt.signal.aborted ? 'interrupted' : 'failed', error: messageOf(cause)
                            }
                        });
                        throw cause;
                    }
                    publish({
                        ...recordsRef.current, [provider]: {
                            request: again, status: 'failed',
                            error: cause instanceof HostRestarted ? cause.message : `${messageOf(cause)} Press Connect to try again.`
                        }
                    });
                    void client.uiEvent({ level: 'warn', event: 'provider.key_connect_unconfirmed', surface: 'admin', cause: messageOf(cause).slice(0, 200),
                        fields: { provider, command_id: request.command_id } }).catch(() => undefined);
                    throw cause;
                }
            }
            throw Object.assign(new Error('Cancellation requested. Connect again to retry the same request.'), {
                code: 'ERR-CANCELLED'
            });
        }
        finally {
            inFlight.current.delete(provider);
        }
    }, [client, freshSetup, publish]);
    const cancelKey = useCallback(async (provider: APIKeyProvider) => {
        const record = recordsRef.current[provider], epoch = generation.current;
        if (!record)
            throw new Error('There is no connection command to cancel.');
        attempts.current.get(provider)?.abort();
        const reply = await acrossEveryDrop(() => client.cancelOnboardingAPIKey(record.request.command_id));
        if (generation.current === epoch) {
            const current = recordsRef.current[provider] ?? record;
            publish({
                ...recordsRef.current, [provider]: {
                    ...current, error: reply.status === 'not_running' ? 'Cancelled.' : connectionCancelLine(reply) // whoever asked looks whether it was added
                }
            });
        }
        return reply;
    }, [client, publish]);
    return {
        value: (provider: APIKeyProvider) => values[provider] ?? '', setValue,
        status: (provider: APIKeyProvider) => records[provider]?.status ?? 'idle',
        reply: (provider: APIKeyProvider) => records[provider]?.reply,
        request: (provider: APIKeyProvider) => records[provider]?.request,
        error: (provider: APIKeyProvider) => records[provider]?.error, connect: connectKey, cancel: cancelKey
    };
}
export type OnboardingAPIKeyController = ReturnType<typeof useOnboardingAPIKeys>;
