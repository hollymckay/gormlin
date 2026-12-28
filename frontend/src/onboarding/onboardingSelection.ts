import type { ProviderTopology, ProviderTopologyRoute } from '../bridge/generated/providers.gen';
import type { RouteModelChoice } from '../bridge/routeModelChoiceClient';
import type { SourceModelsReply } from '../bridge/generated/providers.gen';
import type { ProviderRouteId } from '../providers/providerRoutes';

const fail = (): never => { throw Object.assign(new Error('The exact provider route observation is incomplete.'), { code: 'onboarding_route_identity_unobserved' }); };
export function onboardingModelSelection(inventory: SourceModelsReply, route: ProviderTopologyRoute, model: string,
  mode: RouteModelChoice['execution_mode']): RouteModelChoice {
  if (!inventory.inventory_observed || !inventory.models.some((row) => row.id === model)
    || inventory.account_id !== route.account_id || inventory.route_instance_id !== route.route_instance_id
    || inventory.route_type_id !== route.route_type_id || inventory.credential_reference_id !== route.credential_reference_id
    || !route.execution_modes.includes(mode) || !route.billing_lane_id || !route.enabled) return fail();
  const { route_generation, credential_generation, config_revision, observation_id } = inventory;
  if (route_generation === undefined || credential_generation === undefined || config_revision === undefined || !observation_id) return fail();
  const choice: RouteModelChoice = { account_id: route.account_id, route_instance_id: route.route_instance_id,
    route_type_id: route.route_type_id, credential_reference_id: route.credential_reference_id, billing_lane_id: route.billing_lane_id,
    vendor_model_id: model, execution_mode: mode, route_generation,
    credential_generation, configuration_revision: config_revision, observation_id };
  return choice;
}
export function desiredDefaultPresent(choice: RouteModelChoice | null, topology: ProviderTopology): boolean {
  return Boolean(choice && topology.routes.some((route) => route.enabled && route.account_id === choice.account_id
    && route.route_instance_id === choice.route_instance_id && route.route_type_id === choice.route_type_id
    && route.credential_reference_id === choice.credential_reference_id && route.billing_lane_id === choice.billing_lane_id
    && route.execution_modes.includes(choice.execution_mode)));
}
/** Presentation route for an existing route type: the canonical descriptor or its catalog id (RT-…), which
 * profiles enrolled before the descriptor names (the project lead's Oct-22 profile) carry in the topology. */
export function onboardingProviderRoute(type: string): ProviderRouteId | undefined {
  switch (type) {
    case 'anthropic.subscription.messages': case 'RT-ANTHROPIC-SUBSCRIPTION-MESSAGES': return 'claude-subscription';
    case 'anthropic.api.messages': case 'RT-ANTHROPIC-API-MESSAGES': return 'claude-api';
    case 'openai.subscription.app-server': case 'RT-OPENAI-SUBSCRIPTION-APPSERVER': return 'openai-codex';
    case 'openai.subscription.responses': case 'RT-OPENAI-SUBSCRIPTION-RESPONSES': return 'openai-chatgpt';
    case 'openai.api.http': case 'RT-OPENAI-API-HTTP': return 'openai-api';
    case 'gemini.api.generate-content': case 'RT-GEMINI-API-GENERATE-CONTENT': return 'gemini-api';
    case 'ollama.subscription.cloud-http': case 'RT-OLLAMA-SUBSCRIPTION-CLOUD-HTTP': return 'ollama-cloud';
    case 'ollama.subscription.local-relay': case 'RT-OLLAMA-SUBSCRIPTION-LOCAL-RELAY': return 'ollama-signed-in';
    case 'ollama.local.proxy': case 'RT-OLLAMA-LOCAL-PROXY': return 'ollama-local';
    default: return undefined;
  }
}

/** The services of the list on the first page: the route of a provider, or the kind of an OpenAI-compatible host. */
export type OnboardingService = ProviderRouteId | `compat:${string}`;
export const onboardingService = (route: ProviderTopologyRoute): OnboardingService | undefined =>
  onboardingProviderRoute(route.route_type_id) ?? (route.compat ? `compat:${route.compat.host_kind}` : undefined);
/** The first of the preferred routes that is there, otherwise the first of all. */
const preferredOf = (routes: readonly ProviderTopologyRoute[], preferred: readonly (string | undefined)[]): ProviderTopologyRoute | undefined =>
  preferred.map((id) => routes.find((route) => route.route_instance_id === id)).find(Boolean) ?? routes[0];

/** An account that is connected: an enabled route on an enabled account, a preferred one when it is there.
 * Its availability does not count: right after a start it is not known yet, and the model page says what is wrong with it. */
export function connectedRoute(view: ProviderTopology, ...preferred: readonly (string | undefined)[]): ProviderTopologyRoute | undefined {
  return preferredOf(view.routes.filter((route) => route.enabled && view.accounts.some((account) => account.account_id === route.account_id && account.enabled)), preferred);
}

export interface ExistingAccount { readonly accountId: string; readonly routeInstanceId: string; readonly label: string;
  readonly mode: RouteModelChoice['execution_mode']; readonly count: number }

/** A healthy account the provider graph already holds for this service: the route and its account and
 * credential are enabled and the route is not unavailable. A preferred route is taken when it is there; otherwise the
 * first in the graph's order, named on screen so the person confirms it. count is how many such accounts exist. */
export function existingAccountFor(view: ProviderTopology, service: OnboardingService, ...preferred: readonly (string | undefined)[]): ExistingAccount | undefined {
  const healthy = view.routes.filter((route) => onboardingService(route) === service && route.enabled
    && route.availability !== 'unavailable' && route.availability !== 'disabled' && route.execution_modes.length > 0
    && view.accounts.some((account) => account.account_id === route.account_id && account.enabled)
    && view.credentials.some((credential) => credential.credential_reference_id === route.credential_reference_id && credential.enabled));
  const route = preferredOf(healthy, preferred);
  if (!route) return undefined;
  const label = view.accounts.find((account) => account.account_id === route.account_id)?.label ?? route.account_id;
  return { accountId: route.account_id, routeInstanceId: route.route_instance_id, label, mode: route.execution_modes[0], count: healthy.length };
}
