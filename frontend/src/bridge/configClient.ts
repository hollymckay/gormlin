import type { LastingRequests } from './acrossDrops';
import { SchemaConfigApply, SchemaConfigRead, SchemaPolicySummary, SchemaRequestTargetsRead, SchemaTimePolicySummary } from './generated/config.gen';
import type {
  ConfigApplyReceipt, ConfigPatch, ConfigReadQuery, ConfigView, RequestLimitScope, RequestPolicyQuery, RequestPolicySummary, RequestTargetsView, TimePolicySummary,
} from './generated/config.gen';
import { moneyPolicySummaryRequest } from './moneyPolicyClient';
import type { MoneyPolicyQuery, MoneyPolicySummary } from './generated/moneyPolicy.gen';

export type {
  AccountFullInputWindowEdit, AccountImageGenerationEdit, AccountPlanCreditEdit, AccountShortnameEdit, ConfigAccount, ConfigApplyReceipt, ConfigPatch, ConfigView,
  ContextCompactionSettings, ConversationPermissionTierEdit, ExecRuntimeObservation, ExecRuntimeSnapshot, ExecutionMode, FaceConfig as PalaceToolFaceConfig,
  FaceState as PalaceFaceState, GeneralPatch, GeneralSettings, MCPServerPatch, MCPServerView, ModelPickerPrefs, MoneyLimitRule, OnboardingPreference,
  PageAccessibilityPolicy, PalaceAccessLevel, PalaceFaceAccess, PalaceProfile, PalaceProfileStatus, PermissionTier, PlanCreditSelection, RequestLimitRule, RequestLimitScope, RequestPolicySummary,
  RequestTarget, RequestTargetsView, ResolvedPermissionTier, StandingAgentDefinition, StandingAgentRefusal, TimeLimitRule, TimePolicySummary,
} from './generated/config.gen';

type Request = (kind: string, schema: string, payload: Record<string, unknown>, replies: readonly string[], deadlineMs?: number) => Promise<unknown>;

export interface ConfigApplyPayload {
  readonly command_id?: string;
  readonly patch: ConfigPatch;
}

export interface RequestPolicyClient {
  readonly readConfig: (conversationId?: string) => Promise<ConfigView>;
  readonly readRequestTargets: () => Promise<RequestTargetsView>;
  readonly applyConfig: (payload: ConfigApplyPayload) => Promise<ConfigApplyReceipt>;
  readonly policySummary: (payload: RequestPolicyQuery) => Promise<RequestPolicySummary>;
  readonly timePolicySummary: (payload: RequestPolicyQuery) => Promise<TimePolicySummary>;
  readonly moneyPolicySummary: (payload: MoneyPolicyQuery) => Promise<MoneyPolicySummary>;
}

/** The identity of one request-limit lane, for matching rules to targets. */
export const requestLimitScopeKey = (value: RequestLimitScope): string => JSON.stringify([
  value.account_id, value.route_instance_id, value.model_binding_id ?? '', value.vendor_model_id ?? '',
  value.execution_mode ?? '', value.billing_lane_id, value.intended_class,
]);

// Replies come from Gormlin's own host and are typed by the generated wire
// layer (go run ./tools/wiregen), so they are not re-validated here. Go
// validates every inbound query and patch.
export function configRequests({ setting, once }: LastingRequests): RequestPolicyClient {
  const request: Request = setting;
  return {
    async readConfig(conversationId) {
      const query: ConfigReadQuery = conversationId ? { conversation_id: conversationId } : {};
      return (await request('query', SchemaConfigRead, { ...query }, [SchemaConfigRead], 30_000)) as ConfigView;
    },
    async readRequestTargets() {
      return (await request('query', SchemaRequestTargetsRead, {}, [SchemaRequestTargetsRead], 30_000)) as RequestTargetsView;
    },
    async applyConfig(payload) {
      const command = { command_id: payload.command_id ?? crypto.randomUUID(), patch: payload.patch };
      // An MCP server that is added, removed or renamed a second time is refused; every other patch is a value.
      const server = payload.patch.mcp_server;
      const save = server && (server.op !== 'edit' || server.server?.name !== server.name) ? once : setting;
      const receipt = (await save('command', SchemaConfigApply, command, [SchemaConfigApply], 30_000)) as ConfigApplyReceipt;
      if (receipt.outcome === 'applied') window.dispatchEvent(new Event('gormlin.config.changed'));
      return receipt;
    },
    async policySummary(payload) {
      return (await request('query', SchemaPolicySummary, { ...payload }, [SchemaPolicySummary], 30_000)) as RequestPolicySummary;
    },
    async timePolicySummary(payload) {
      return (await request('query', SchemaTimePolicySummary, { ...payload }, [SchemaTimePolicySummary], 30_000)) as TimePolicySummary;
    },
    moneyPolicySummary: (payload) => moneyPolicySummaryRequest(request, payload),
  };
}
