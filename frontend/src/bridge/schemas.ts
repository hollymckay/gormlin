/**
 * Flat wire shapes for the page<->host bridge (native messaging, never CDP).
 *
 * transport.ts flattens the host string envelope into
 * {kind, schema_version, correlation_id, payload}. Names match the Go seams
 * in internal/seam. No React dependencies.
 */
import type { CorrelationId } from './wireIds';
import { SchemaViewerFramePage } from './generated/conversation.gen';
import { SchemaStateChanged } from './generated/stateChanged.gen';
import { SchemaJobsActions } from './generated/jobs.gen';
import { SchemaBrowserExtensions } from './generated/browserExtensions.gen';
export type { OperationId, TraceId, CommandId, ConversationId, HeadId, ModelBindingId, CorrelationId } from './wireIds';
import { Schema } from './schemaNames';
import type { HostDiagnosticsReply } from './generated/hostDiagnostics.gen';
import { SchemaAskUserAnswer, SchemaAskUserPending } from './generated/askUser.gen';
import { SchemaComputerUse } from './generated/computerUse.gen';
import { SchemaMCPCatalog, SchemaMCPControl, SchemaMCPStatus } from './generated/mcpClient.gen';
import { SchemaNativeOrphanAbandon, SchemaOrphanInspect, SchemaOrphanRelease } from './generated/orphanRecovery.gen';
import { SchemaPermissionGrants, SchemaPermissionRevoke } from './generated/security.gen';
import { SchemaImageImport } from './generated/imageImport.gen';
import { ChildResultLabelSchema, ChildResultLabelsSchema } from './generated/childResult.gen';
import { SchemaClipboardRequest, SchemaClipboardOutcome } from './generated/clipboard.gen';
import { SchemaBrowserPageActivated } from './generated/browser.gen';
import { SchemaWebMCPState, SchemaWebMCPConsentAnswer, SchemaWebMCPInteractionAnswer, SchemaWebMCPGrantForget } from './generated/webmcp.gen';
import { SchemaPlanDecide, SchemaPlanState } from './generated/plan.gen';
import {
  ClaudeCodeInstallSchema, ClaudeCodeSignInSchema, CodexInstallSchema, CredentialDiscoverySchema, OnboardingAPIKeySchema,
  ProviderModelsReadSchema, ProviderModelsRefreshSchema, ProviderTopologySchema, SourceModelsSchema, SourceModelsReadSchema, type ProviderTopology,
} from './generated/providers.gen';
import { OnboardingLocalModelsSchema } from './generated/onboardingLocal.gen';
import { OnboardingWorkspaceSchema } from './generated/onboardingWorkspace.gen';
import { SchemaConversationWorkspace as CONVERSATION_WORKSPACE } from './generated/conversationWorkspace.gen';
import { SchemaConversationSelection as CONVERSATION_SELECTION, SchemaAgentRoute as AGENT_ROUTE } from './generated/conversationContinuity.gen'; import { HeartbeatControlSchema } from './generated/heartbeat.gen';
import { SchemaPalaceIndexControl, SchemaPalaceIndexEstimate, SchemaPalaceIndexStart, SchemaPalaceIndexStatus, SchemaPalaceMemoryGet, SchemaPalaceMemoryMutate, SchemaPalaceMemoryQuery, SchemaPalaceSemanticEmbed, SchemaPalaceSemanticSearch } from './generated/palace.gen';
export { Schema, type SchemaValue } from './schemaNames';
/** Stable errors from the message, bridge and conversation seams (generated from seam.Code). */
export type ErrorCode = Code;
export type { ExecutionMode };
import type { Accepted, ErrorEvent, ExecutionMode, Result, StartupStatus } from './generated/messageEvents.gen';
import type { BridgeErrorPayload, Code, HostReady } from './generated/hostEvents.gen';
import type { PageStreamEvent } from './generated/streamDelta.gen';
import type { TranscriptPage, MessageCancelReply as MessageCancelReplyPayload } from './generated/wireDetail.gen';
import type { BrowserStateEvent as BrowserStatePayload } from './generated/browser.gen';
import type { NativeCatalogMutationReply, NativeCatalogOffer } from './nativeCatalogClient';
// --- Inbound (host -> page) payloads ---
/** The message events are generated from seam.Accepted / seam.Result / seam.ErrorEvent. */
export type MessageAcceptedPayload = Accepted;
/** The stream event as the host posts it: `delta` is the flat per-event-type page payload. */
export type MessageStreamPayload = PageStreamEvent;
export type MessageResultPayload = Result;
export type MessageErrorPayload = ErrorEvent;
/** gormlin.host.ready.v1, generated from hostwire.HostReady. */
export type HostReadyPayload = HostReady;
/** Value-only startup state emitted by the host independently of HostReady. */
export type StartupStatusPayload = StartupStatus;
export interface MessageAcceptedEvent { readonly kind: 'event'; readonly schema_version: typeof Schema.MessageAccepted; readonly correlation_id: CorrelationId; readonly payload: MessageAcceptedPayload }
export interface MessageStreamEvent { readonly kind: 'event'; readonly schema_version: typeof Schema.MessageStream; readonly correlation_id: CorrelationId; readonly payload: MessageStreamPayload }
export interface MessageResultEvent { readonly kind: 'event'; readonly schema_version: typeof Schema.MessageResult; readonly correlation_id: CorrelationId; readonly payload: MessageResultPayload }
export interface MessageErrorEvent { readonly kind: 'event'; readonly schema_version: typeof Schema.MessageError; readonly correlation_id: CorrelationId; readonly payload: MessageErrorPayload }
export interface HostReadyEvent { readonly kind: 'event'; readonly schema_version: typeof Schema.HostReady; readonly correlation_id: CorrelationId; readonly payload: HostReadyPayload }
export interface StartupStatusEvent { readonly kind: 'event'; readonly schema_version: typeof Schema.StartupStatus; readonly correlation_id: CorrelationId; readonly payload: StartupStatusPayload }
/** Page->host, posted by shell/useStageRect.ts on mount/resize/tab-change
 * (rAF-debounced). x/y/w/h are getBoundingClientRect() CSS px; dpr is
 * window.devicePixelRatio. Popup border boxes occlude only their own area. */
export interface StageOcclusion {
  readonly x: number; readonly y: number; readonly w: number; readonly h: number;
  readonly radius?: number;
}
export interface StageRectPayload {
  readonly panel: 'browser';
  readonly x: number; readonly y: number; readonly w: number; readonly h: number;
  readonly dpr: number; readonly visible: boolean;
  readonly occlusions?: readonly StageOcclusion[];
  /** Echo of a host observation, measured after its remeasure event. */
  readonly projection_epoch?: string;
  readonly projection_zoom?: number;
}
export interface BrowserStateEvent { readonly kind: 'event'; readonly schema_version: typeof Schema.BrowserState; readonly correlation_id: CorrelationId; readonly payload: BrowserStatePayload }
export interface HostDiagnosticsReplyEnvelope { readonly kind: 'reply'; readonly schema_version: typeof Schema.HostDiagnostics; readonly correlation_id: CorrelationId; readonly payload: HostDiagnosticsReply }
export interface TranscriptLoadReply { readonly kind: 'reply'; readonly schema_version: typeof Schema.TranscriptLoad; readonly correlation_id: CorrelationId; readonly payload: TranscriptPage }
export interface MessageCancelReply { readonly kind: 'reply'; readonly schema_version: typeof Schema.MessageCancel; readonly correlation_id: CorrelationId; readonly payload: MessageCancelReplyPayload }
/** gormlin.bridge.error.v1: the router's refusal envelope, generated from hostwire.BridgeErrorPayload. */
export type { BridgeErrorPayload };
export interface BridgeErrorReply { readonly kind: 'reply'; readonly schema_version: typeof Schema.BridgeError; readonly correlation_id: CorrelationId; readonly payload: BridgeErrorPayload }
export interface ProviderTopologyReply { readonly kind: 'reply'; readonly schema_version: typeof ProviderTopologySchema; readonly correlation_id: CorrelationId; readonly payload: ProviderTopology }
export interface NativeCatalogReply { readonly kind: 'reply'; readonly schema_version: typeof Schema.NativeCatalog; readonly correlation_id: CorrelationId; readonly payload: NativeCatalogOffer }
export interface NativeRefreshReply { readonly kind: 'reply'; readonly schema_version: typeof Schema.NativeRefresh; readonly correlation_id: CorrelationId; readonly payload: NativeCatalogMutationReply }
export type InboundEnvelope =
  | MessageAcceptedEvent | MessageStreamEvent | MessageResultEvent | MessageErrorEvent | HostReadyEvent | StartupStatusEvent
  | HostDiagnosticsReplyEnvelope | TranscriptLoadReply | MessageCancelReply | BridgeErrorReply | BrowserStateEvent | ProviderTopologyReply | NativeCatalogReply | NativeRefreshReply;
// Checks the envelope shape and known schema; payload fields need their own validators.
export interface BridgeParseError {
  readonly ok: false;
  readonly reason: 'not-an-object' | 'invalid-kind' | 'missing-schema-version'
    | 'unknown-schema-version' | 'missing-correlation-id' | 'missing-payload';
  readonly received: unknown;
}
const INBOUND_SCHEMA_VALUES: ReadonlySet<string> = new Set([
  SchemaStateChanged, SchemaViewerFramePage, SchemaBrowserExtensions,
  SchemaAskUserPending, SchemaAskUserAnswer, SchemaPermissionGrants, SchemaPermissionRevoke, SchemaPlanState, SchemaPlanDecide,
  SchemaWebMCPState, SchemaWebMCPConsentAnswer, SchemaWebMCPInteractionAnswer, SchemaWebMCPGrantForget,
  Schema.ReviewQuery,
  Schema.ReviewCommand,
  Schema.MessageAccepted, Schema.MessageStream, Schema.MessageResult, Schema.MessageError,
  Schema.HostReady, Schema.StartupStatus, Schema.HostDiagnostics, Schema.TranscriptLoad, Schema.ChildResultNavigation, Schema.ChildResultObservation, Schema.ChildResultCaptureRefusals, ChildResultLabelSchema, ChildResultLabelsSchema, Schema.MessageCancel, Schema.BridgeError,
  Schema.BrowserState, Schema.BrowserControl, SchemaBrowserPageActivated, Schema.RecoveryInspect, Schema.RecoveryContinue,
  SchemaComputerUse,
  Schema.RecoveryPreview, Schema.RecoveryAdopt,
  Schema.RecoveryStop,
  Schema.JobsList, Schema.JobsStatus, Schema.JobsOutput, SchemaJobsActions, Schema.JobsCancel, Schema.JobsResolveResources, Schema.JobsArchive, Schema.JobsUnarchive, Schema.JobsDelete, Schema.JobsArchived,
  Schema.UsageSummary,
  Schema.UsageHistory,
  Schema.BillingReport,
  ProviderTopologySchema,
  ProviderModelsReadSchema, ProviderModelsRefreshSchema, OnboardingAPIKeySchema, OnboardingLocalModelsSchema, OnboardingWorkspaceSchema, CONVERSATION_WORKSPACE, CONVERSATION_SELECTION, AGENT_ROUTE, HeartbeatControlSchema,
  Schema.ConfigRead, Schema.ConfigApply, Schema.ConfigFileStatus, Schema.RequestPolicySummary, Schema.TimePolicySummary, Schema.MoneyPolicySummary, Schema.PolicyParksRead, Schema.PolicyParkRule, Schema.RequestTargetsRead,
  SchemaMCPStatus, SchemaMCPControl, SchemaMCPCatalog,
  Schema.ConversationCatalog, Schema.ConversationNew, Schema.ConversationRename, Schema.AgentConversationNew, Schema.ConversationResume,
  Schema.ConversationPromote, Schema.ConversationDetach, Schema.ConversationDuplicate, Schema.ConversationTabPreference, Schema.GlobalWork, Schema.ConversationHydrate,
  Schema.ConversationModelChoice,
  Schema.ConversationFrames, Schema.ConversationAck,
  Schema.NativeCatalog, Schema.NativeRefresh,
  Schema.DAGSnapshot, Schema.DAGMutation, Schema.DAGLogExported, Schema.DAGHoldMutation,
  Schema.LiveControlQuery, Schema.LiveControlCommand, Schema.LiveControlRead, Schema.LiveControlHistory,
  SchemaOrphanInspect, SchemaOrphanRelease, Schema.OrphanReleased, SchemaNativeOrphanAbandon, Schema.NativeOrphanAbandoned,
  SchemaImageImport,
  Schema.TeamsRead, Schema.TeamsSend, Schema.TeamsMarkRead, Schema.TeamsRecover,
  Schema.TeamsChannelsList, Schema.TeamsChannelsManage,
  Schema.AlertsRead, Schema.AlertsApply,
  CredentialDiscoverySchema, SourceModelsSchema, SourceModelsReadSchema, Schema.NativeFilePick,
  CodexInstallSchema, ClaudeCodeInstallSchema, ClaudeCodeSignInSchema,
  Schema.PalaceDatabases, Schema.PalaceDatabaseCreate, Schema.PalaceRecent, Schema.PalaceSet,
  SchemaPalaceMemoryQuery, SchemaPalaceMemoryGet, SchemaPalaceMemoryMutate, Schema.PalaceGraphQuery, Schema.PalaceGraphMutate, SchemaPalaceSemanticEmbed, SchemaPalaceSemanticSearch, SchemaPalaceIndexStart, SchemaPalaceIndexStatus, SchemaPalaceIndexControl, SchemaPalaceIndexEstimate,
  Schema.PalaceRecallQuery, Schema.PalaceCitationsQuery, Schema.PalaceSimilarityNeighbors, Schema.PalaceSimilarityStats, Schema.PalaceSimilarityTask,
  // Right-click menu clipboard requests and Browser-page outcomes arrive as host events.
  SchemaClipboardRequest, SchemaClipboardOutcome, Schema.ShellContextMenuCommand, Schema.ShellContextMenuNotice,
]);
/** True when the page lists this schema as one the host may push or reply with unprompted. */
export const isListedInboundSchema = (schema: unknown): boolean => typeof schema === 'string' && INBOUND_SCHEMA_VALUES.has(schema);
function isRecord(value: unknown): value is Record<string, unknown> { return typeof value === 'object' && value !== null; }
export function parseInbound(flat: unknown, expectedReplySchemas: readonly string[] = []): InboundEnvelope | BridgeParseError {
  if (!isRecord(flat)) return { ok: false, reason: 'not-an-object', received: flat };
  if (flat.kind !== 'event' && flat.kind !== 'reply') return { ok: false, reason: 'invalid-kind', received: flat.kind };
  if (typeof flat.schema_version !== 'string') return { ok: false, reason: 'missing-schema-version', received: flat.schema_version };
  // The pending request owns its reply schema; unsolicited events still need a known schema.
  if (!INBOUND_SCHEMA_VALUES.has(flat.schema_version)
    && !(flat.kind === 'reply' && expectedReplySchemas.includes(flat.schema_version)))
    return { ok: false, reason: 'unknown-schema-version', received: flat.schema_version };
  if (typeof flat.correlation_id !== 'string') return { ok: false, reason: 'missing-correlation-id', received: flat.correlation_id };
  if (!isRecord(flat.payload)) return { ok: false, reason: 'missing-payload', received: flat.payload };
  return flat as unknown as InboundEnvelope;
}
