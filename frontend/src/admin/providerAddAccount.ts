import { connectionCancelLine, type ProviderConnectionCancelReply } from '../bridge/providerConnectionCancel';
import type { EnrollmentRoute } from '../bridge/enrollmentRoute';
import type { ProviderEnrollment } from '../bridge/generated/providers.gen';
import type { ProviderTopology } from '../bridge/generated/providers.gen';
import type { ProviderRouteEnrollment } from '../bridge/generated/providers.gen';
import type { CredentialDiscoveryCause, CredentialSourceKind, CredentialSourceProvider, CredentialSourceState, DiscoveredCredentialSource } from '../bridge/generated/providers.gen';
import type { SourceModelsCause, SourceModelsRequest } from '../bridge/generated/providers.gen';
import { causeTypeOf, refusalPresentation } from '../bridge/refusalCause';
import { stateFor, type PresentationState } from '../state-vocab';
import { routeKind } from './providerAccounts';
/*
 * Add account: every fact this module derives comes from a discovered
 * credential source, never a typed field. `routeForSource` is the one place
 * a discovered (provider, kind, env_name) tuple becomes an EnrollmentRoute;
 * nothing else guesses. `kind`-as-a-word (subscription/API/local/…) is not
 * reinvented here — routeKind() from providerAccounts.ts is the single
 * authoritative source, reused so the Add-account row and the Providers list
 * describe the same enrollment the same way.
 */
export type ProviderKey = 'claude' | 'openai' | 'gemini' | 'ollama' | 'codex';
export interface ProviderChoice {
    readonly key: ProviderKey;
    readonly label: string;
    /** The credential-discovery.v1 provider key this choice corresponds to. */
    readonly discoveryProvider: CredentialSourceProvider;
}
export const PROVIDERS: readonly ProviderChoice[] = [
    {
        key: 'claude', label: 'Claude', discoveryProvider: 'anthropic'
    },
    {
        key: 'openai', label: 'OpenAI', discoveryProvider: 'openai'
    },
    {
        key: 'gemini', label: 'Gemini', discoveryProvider: 'gemini'
    },
    {
        key: 'ollama', label: 'Ollama', discoveryProvider: 'ollama'
    },
    {
        key: 'codex', label: 'Codex', discoveryProvider: 'codex'
    },
];
/** Paste-a-key is only meaningful where an api-key.v1 route exists. */
export const KEY_PASTE_PROVIDERS: ReadonlySet<CredentialSourceProvider> = new Set(['anthropic', 'openai', 'gemini', 'ollama']);
export interface DerivedRoute {
    readonly route: EnrollmentRoute;
    readonly baseUrl: string;
    readonly environmentName: string;
    readonly localOnly: boolean;
    readonly executionMode?: 'ordinary' | 'native_agent';
    readonly nativeExecutable?: string;
    readonly nativeInstallationPath?: string;
}
const ANTHROPIC_ORIGIN = 'https://api.anthropic.com';
/**
 * The one place a discovered row becomes a route. Per
 * the fixed credential-discovery candidate table:
 * ANTHROPIC_API_KEY / CLAUDE_CODE_OAUTH_TOKEN (anthropic), OPENAI_API_KEY
 * (openai), GEMINI_API_KEY / GOOGLE_API_KEY (gemini), OLLAMA_API_KEY
 * (ollama), plus the two ollama endpoint kinds and codex's resolved exe path
 * (only ever set by the host, on a 'found' row - never typed here).
 */
export function routeForSource(source: DiscoveredCredentialSource): DerivedRoute | null {
    const env = source.env_name ?? '';
    switch (source.provider) {
        case 'anthropic':
            if (source.kind === 'claude-signin-file')
                return {
                    route: 'anthropic.subscription.messages', baseUrl: ANTHROPIC_ORIGIN, environmentName: '', localOnly: false
                };
            if (source.kind === 'env' && env === 'ANTHROPIC_API_KEY')
                return {
                    route: 'anthropic.api.messages', baseUrl: ANTHROPIC_ORIGIN, environmentName: env, localOnly: false
                };
            if (source.kind === 'env' && env === 'CLAUDE_CODE_OAUTH_TOKEN')
                return {
                    route: 'anthropic.subscription.messages', baseUrl: ANTHROPIC_ORIGIN, environmentName: env, localOnly: false
                };
            return null;
        case 'openai':
            return source.kind === 'env' && env === 'OPENAI_API_KEY'
                ? {
                    route: 'openai.api.http', baseUrl: 'https://api.openai.com', environmentName: env, localOnly: false
                } : null;
        case 'gemini':
            return source.kind === 'env' && (env === 'GEMINI_API_KEY' || env === 'GOOGLE_API_KEY')
                ? {
                    route: 'gemini.api.generate-content', baseUrl: 'https://generativelanguage.googleapis.com', environmentName: env, localOnly: false
                } : null;
        case 'ollama':
            if (source.kind === 'ollama-local' && source.endpoint)
                return {
                    route: 'ollama.local.proxy', baseUrl: source.endpoint, environmentName: '', localOnly: true
                };
            if (source.kind === 'ollama-signed-in' && source.endpoint)
                return {
                    route: 'ollama.subscription.local-relay', baseUrl: source.endpoint, environmentName: '', localOnly: false
                };
            if (source.kind === 'env' && env === 'OLLAMA_API_KEY')
                return {
                    route: 'ollama.subscription.cloud-http', baseUrl: 'https://ollama.com', environmentName: env, localOnly: false
                };
            return null;
        case 'codex':
            // 'found' is the only state where the host has resolved a real, usable
            // path - via its known-location search (PATH entries included, per the
            // 2026-09-21 known-location search and operator override decision) or a
            // user-picked file the host itself resolved through the native OS file
            // picker. Either way the path is host-resolved; never typed here.
            return source.kind === 'codex-executable' && source.state === 'found' && source.endpoint
                ? {
                    route: 'openai.subscription.app-server', baseUrl: 'https://api.openai.com/v1', environmentName: '', localOnly: false, executionMode: 'native_agent', nativeExecutable: source.endpoint, nativeInstallationPath: source.installation_path ?? source.endpoint
                }
                : null;
    }
}
export const defaultAccountName = (providerLabel: string, kind: string, taken: readonly string[], endpointSuffix = ''): string => {
    const base = `${providerLabel} ${kind}${endpointSuffix ? ` ${endpointSuffix}` : ''}`.trim();
    let name = base, n = 2;
    while (taken.includes(name))
        name = `${base} connection ${n++}`;
    return name;
};
// Read-side aliases of the host's supported enrollment/catalog identifiers.
const enrollmentRouteIDs: Readonly<Record<string, string>> = {
    'gemini.api.generate-content': 'RT-GEMINI-API-GENERATE-CONTENT',
    'ollama.local.proxy': 'RT-OLLAMA-LOCAL-PROXY',
    'ollama.subscription.cloud-http': 'RT-OLLAMA-SUBSCRIPTION-CLOUD-HTTP',
    'ollama.subscription.local-relay': 'RT-OLLAMA-SUBSCRIPTION-LOCAL-RELAY',
    'anthropic.subscription.messages': 'RT-ANTHROPIC-SUBSCRIPTION-MESSAGES',
    'openai.subscription.app-server': 'RT-OPENAI-SUBSCRIPTION-APPSERVER',
    'openai.subscription.responses': 'RT-OPENAI-SUBSCRIPTION-RESPONSES',
    'anthropic.api.messages': 'RT-ANTHROPIC-API-MESSAGES', 'openai.api.http': 'RT-OPENAI-API-HTTP',
};
/** Exact committed desired identity recognizes enrollment even without a current resource. */
export function observedRouteEnrollment(view: ProviderTopology, request: ProviderRouteEnrollment): boolean {
    const route = view.routes.find((row) => row.route_instance_id === request.route_instance_id);
    return view.accounts.some((row) => row.account_id === request.account_id)
        && view.billing_lanes.some((row) => row.billing_lane_id === request.billing_lane_id)
        && view.credentials.some((row) => row.credential_reference_id === request.credential_reference_id
            && row.account_id === request.account_id && row.source_id === request.credential_source_id)
        && route?.account_id === request.account_id && (route.route_type_id === request.route_type_id || route.route_type_id === enrollmentRouteIDs[request.route_type_id])
        && route.billing_lane_id === request.billing_lane_id && route.credential_reference_id === request.credential_reference_id
        && route.execution_modes.length === 1 && route.execution_modes[0] === request.execution_mode;
}
/** The fields the Add-account form fills in; ids and the command identity are minted at enrol time. */
export type ProviderEnrollmentDraft = Omit<ProviderEnrollment, 'command_id' | 'account_id' | 'billing_lane_id'
  | 'route_instance_id' | 'credential_source_id' | 'credential_reference_id' | 'model_binding_id'>;

export function buildEnrollDraft(provider: ProviderChoice, derived: DerivedRoute, name: string, vendorModelId: string): ProviderEnrollmentDraft {
    return {
        route_type_id: derived.route, base_url: derived.baseUrl,
        environment_name: derived.environmentName, local_only: derived.localOnly,
        execution_mode: derived.executionMode ?? 'ordinary',
        ...(derived.nativeExecutable ? {
            native_executable: derived.nativeExecutable
        } : {}),
        ...(derived.nativeInstallationPath ? { native_installation_path: derived.nativeInstallationPath } : {}),
        account_label: name, account_purpose: routeKind(derived.route) || provider.label,
        billing_lane_label: name, route_label: name, vendor_model_id: vendorModelId, binding_label: vendorModelId,
    };
}
export function sourceModelsRequest(source: DiscoveredCredentialSource): SourceModelsRequest {
    return {
        command_id: crypto.randomUUID(), source_id: source.source_id, provider: source.provider, kind: source.kind,
        ...(source.env_name === undefined ? {} : {
            env_name: source.env_name
        }),
        ...(source.endpoint === undefined ? {} : {
            endpoint: source.endpoint
        })
    };
}
/** One glyph+word per discovered row. Never a paragraph. */
export function sourceIndicatorState(state: CredentialSourceState): PresentationState {
    if (state === 'found')
        return stateFor('healthy');
    if (state === 'unreachable')
        return stateFor('unavailable');
    if (state === 'not-checked')
        return stateFor('failed');
    return stateFor('empty');
}
const DISCOVERY_CAUSE: Readonly<Record<CredentialDiscoveryCause, string>> = {
    'endpoint-unreachable': 'Endpoint not reachable',
    'observation-unavailable': 'Could not observe',
    'path-search-not-authorized': 'PATH search not authorized',
};
export const sourceCauseText = (source: DiscoveredCredentialSource): string | undefined => source.cause_type ? DISCOVERY_CAUSE[source.cause_type] : undefined;
const MODELS_CAUSE: Readonly<Record<SourceModelsCause, string>> = {
    'credential-absent': 'Credential not available',
    'credential-unreadable': 'Credential file unreadable',
    'credential-rejected': 'Credential rejected',
    'provider-unavailable': 'Provider not reachable',
    'inventory-invalid': 'Model list invalid',
    unsupported: 'Not supported',
};
/**
 * Where a source's own word is more use than the generic one. The Codex arm
 * lists by asking the program (the codex arm), so the one
 * failure a person can act on themselves is a missing sign-in, and the word
 * names the command that fixes it. Every other cause keeps the generic word:
 * the page must not assert a reason the host did not report.
 */
const MODELS_CAUSE_BY_KIND: Readonly<Partial<Record<CredentialSourceKind, Partial<Record<SourceModelsCause, string>>>>> = {
    'codex-executable': {
        'credential-absent': 'Not signed in — run `codex login` in a terminal'
    },
};
export const sourceModelsCauseText = (cause: SourceModelsCause | undefined, kind?: CredentialSourceKind): string | undefined => cause === undefined ? undefined
    : (kind === undefined ? undefined : MODELS_CAUSE_BY_KIND[kind]?.[cause]) ?? MODELS_CAUSE[cause];
/**
 * One line per refusal. The diagnostics log carries the rest.
 *
 * cause_type (the additive refusal classification) wins
 * when the host sent one - it is a closed, host-owned vocabulary, so its
 * word is always at least as accurate as the code/message sniffing below.
 * An absent or unrecognized cause_type falls back to that existing mapping
 * unchanged.
 */
export function enrollmentFailureLine(error: unknown): string {
    const code = error && typeof error === 'object' && 'code' in error && typeof error.code === 'string' ? error.code : '';
    const message = error && typeof error === 'object' && 'message' in error && typeof error.message === 'string' ? error.message : '';
    const tag = /^ERR-[A-Z0-9-]{1,80}$/.test(code) ? ` (${code})` : '';
    const classified = refusalPresentation(causeTypeOf(error));
    return message || `${classified?.word ?? 'Provider connection failed'}${tag}`;
}
/** What a cancel came to. The app had nothing running: whether the account was added is looked up, not left to the person. */
export async function cancelledLine(reply: ProviderConnectionCancelReply, routeInstanceId: string | undefined, refreshTopology: () => Promise<ProviderTopology | undefined>): Promise<string> {
    if (reply.status === 'applied') return 'The account was connected before you cancelled. It is kept.';
    const seen = reply.status === 'not_running' && routeInstanceId !== undefined ? await refreshTopology().catch(() => undefined) : undefined;
    if (!seen) return connectionCancelLine(reply);
    return seen.routes.some((row) => row.route_instance_id === routeInstanceId) ? 'The account was connected before you cancelled. It is kept.' : 'Cancelled. No account was added.';
}
/** The glyph half of enrollmentFailureLine's word, for a caller that pairs both. Falls back to the generic failed state. */
export function enrollmentFailureState(error: unknown): PresentationState {
    return refusalPresentation(causeTypeOf(error))?.state ?? stateFor('failed');
}
export type { ProviderEnrollment };
