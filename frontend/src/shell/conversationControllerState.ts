import type { HostReady } from '../bridge/client';
import type { ConversationHydrationReply } from '../bridge/conversationClient';
import type { ConversationAttachment, ConversationCoordinate, ConversationFrame, ConversationFramePayload, ConversationHistoryItem, ConversationHistoryPage } from '../bridge/generated/conversation.gen';
import type { ConversationScope } from '../bridge/conversationInboxClient';
import type { ComposerImage, ComposerOperation } from './composerTypes';
import { projectConversationFrames } from './conversationFrameProjection';
import { endedTurnBytes, retainFrames } from './conversationFrameRetention';
import { historyProjection, hydrateHistory, prependHistory, type ConversationHistoryWindow } from './conversationHistory';
import type { ShellMessage } from './transcriptModel';
import type { ActiveWorkItem } from '../bridge/generated/globalWork.gen';
import { isQualifiedModelChoice, type ConversationModelChoice } from '../bridge/conversationModelChoiceClient';
import type { RouteModelChoice } from './routeModelChoice';
import type { InboxItem } from '../bridge/conversationInboxClient';
import { mergeLocalNotices } from './conversationNotices';

export interface LocalOperation extends ComposerOperation { readonly messageId?: string }
/** One retained dispatch row plus the attachment whose hydration produced it.
 * The host's dispatch journal is process-local and answered per attachment: a
 * row hydrated under an older attachment is not evidence about a newer one
 * until that attachment's own hydration lands. */
export type HydratedDispatch = NonNullable<ConversationHydrationReply['dispatches']>[number]
  & { readonly attachment_id: string };
/** An outcome observed while the tab was inactive; cleared when it is selected. */
export type TabSignal = 'finished' | 'failed' | 'waiting';
export interface ConversationController {
	readonly inbox: readonly InboxItem[];
  readonly id: string;
  readonly title: string;
  readonly coordinate: ConversationCoordinate;
  readonly attachment: ConversationAttachment | null;
  readonly history: ConversationHistoryWindow | null;
  readonly frameLog: readonly ConversationFrame[];
  /** Highest durable sequence the paged reader has scanned, including rows
   * intentionally filtered from the public frame projection. */
  readonly scannedSequence: number;
  readonly snapshotSequence: number;
  readonly throughSequence: number;
  readonly messages: readonly ShellMessage[];
  readonly notices: readonly ShellMessage[];
  readonly draft: string;
  readonly images: readonly ComposerImage[];
  readonly operations: readonly LocalOperation[];
  readonly localOperations: readonly LocalOperation[];
  readonly dispatches: readonly HydratedDispatch[];
  readonly selectedRouteModel: RouteModelChoice | null;
  readonly modelChoiceSource: ConversationModelChoice['source'];
  readonly modelChoiceEffort: string;
  readonly modelChoiceEffortOverride: string;
  readonly modelChoiceEffortSource: ConversationModelChoice['effort_source'];
  readonly modelChoiceInheritedEffort: string;
  readonly modelChoiceInheritedSource: 'agent' | 'admin';
  /** The conversation's own window choice: '' (not chosen), 'price_line' or 'full'. */
  readonly modelChoiceWindow: string;
  readonly modelChoiceProjectionInvalid: boolean;
  readonly modelChoiceRevision: number;
  readonly modelChoiceInitialized: boolean;
  readonly modelChoiceEpoch: number;
  readonly stale: string | null;
  /** What a new branch carried over and what it could not (branch receipt), until dismissed. */
  readonly branchNotice?: string | null;
  readonly unread: number;
  readonly signal: TabSignal | null;
  readonly muted: boolean;
  readonly presentationRevision: number;
  readonly liveOperations: readonly ActiveWorkItem[];
  readonly hydrated: boolean;
}

export function newController(coordinate: ConversationCoordinate, attachment: ConversationAttachment | null,
  title: string): ConversationController {
  return { id: coordinate.conversation_id, title, coordinate, attachment,
	  inbox: [],
    history: null, frameLog: [], scannedSequence: 0, snapshotSequence: 0, throughSequence: 0,
    messages: [], notices: [], draft: '', images: [], operations: [], localOperations: [],
    dispatches: [], selectedRouteModel: null,
    modelChoiceSource: 'none', modelChoiceEffort: '',
    modelChoiceEffortOverride: '', modelChoiceEffortSource: 'admin', modelChoiceInheritedEffort: '', modelChoiceInheritedSource: 'admin', modelChoiceWindow: '', modelChoiceProjectionInvalid: false,
    modelChoiceRevision: 0, modelChoiceInitialized: false, modelChoiceEpoch: 0,
    stale: null, unread: 0, signal: null, muted: false, presentationRevision: 0, liveOperations: [], hydrated: false };
}

export function bootCoordinate(ready: HostReady): ConversationCoordinate {
  return { conversation_id: ready.conversation_id, standing_agent_id: ready.standing_agent_id,
    head_id: ready.conversation_head_id, generation: ready.conversation_generation };
}

export function scopeOf(controller: ConversationController): ConversationScope | undefined {
  const a = controller.attachment;
  return a === null ? undefined : { ...controller.coordinate, attachment_id: a.attachment_id,
    attachment_revision: a.attachment_revision };
}

/** Recover the immutable accepted coordinate for a retained operation. The
 * controller's current head may have advanced while the operation was live. */
export function scopeForOperation(controller: ConversationController, operationID: string): ConversationScope | undefined {
  const attachment = controller.attachment;
  const frame = controller.frameLog.find((candidate) => candidate.operation_id === operationID
    && candidate.schema_version === 'gormlin.message.accepted.v1');
  if (attachment === null || frame === undefined) return undefined;
  const body: unknown = frame.payload;
  const outer = typeof body === 'object' && body !== null && !Array.isArray(body) ? body as Record<string, unknown> : {};
  const value = typeof outer.payload === 'object' && outer.payload !== null && !Array.isArray(outer.payload)
    ? outer.payload as Record<string, unknown> : outer;
  const head = typeof value.conversation_head_id === 'string' ? value.conversation_head_id : '';
  const generation = value.expected_conversation_generation;
  if (head === '' || !Number.isSafeInteger(generation) || (generation as number) < 0) return undefined;
  return { conversation_id: controller.id, standing_agent_id: controller.coordinate.standing_agent_id,
    head_id: head, generation: generation as number, attachment_id: attachment.attachment_id,
    attachment_revision: attachment.attachment_revision };
}

export function sameAttachment(a: ConversationAttachment | null, b: ConversationAttachment | null): boolean {
  return a !== null && b !== null && a.attachment_id === b.attachment_id
    && a.attachment_revision === b.attachment_revision;
}

export function withLiveOperations(item: ConversationController, observations: readonly ActiveWorkItem[],
  asOf: string | undefined, scope: string | undefined, completeness: string | undefined): ConversationController {
  const observedAt = typeof asOf === 'string' ? Date.parse(asOf) : Number.NaN;
  // A qualified pushed snapshot remains current until its owner invalidates it.
  // Local edits and elapsed time are not host lifecycle evidence.
  const fresh = scope === 'host-active-work' && completeness === 'active-only'
    && Number.isFinite(observedAt);
  const liveOperations = fresh ? observations.filter((operation) => operation.conversation_id === item.id
    && operation.standing_agent_id === item.coordinate.standing_agent_id) : [];
  // A provider-route wait changes what the user must be shown, not the state.
  const key = (operation: ActiveWorkItem) => `${operation.operation_id}:${operation.state}:${operation.provider_wait?.reason ?? ''}:${operation.provider_wait?.until ?? ''}`;
  const before = item.liveOperations.map(key).join('|');
  const after = liveOperations.map(key).join('|');
  return before === after ? item : mergeControllerFrames({ ...item, liveOperations }, [], true);
}

const ENDED = ['completed', 'failed', 'cancelled', 'interrupted'];
/** The turn at work here, and so the one a Stop press is for: the host's own list of running turns says which, never the
 * loaded messages. The list can be a moment old, so a turn whose end has already arrived is left out. */
export function runningTurn(item: ConversationController | null | undefined): string | undefined {
  const live = item?.liveOperations.filter((operation) => !ENDED.includes(operationState(item, operation.operation_id) ?? '')) ?? [];
  return (live.find((operation) => operation.state !== 'queued') ?? live[live.length - 1])?.operation_id;
}

/** A turn is at work, or one asked for on this page is on its way to the host. */
export const hasActiveConversationWork = (item: ConversationController | null | undefined): boolean =>
  runningTurn(item) !== undefined || item?.localOperations.some((operation) => operation.state === 'requested') === true;

/** How far one operation is, from its live row or, once it is saved history, from there. */
export const operationState = (item: ConversationController | null | undefined, operationID: string | undefined) =>
  [...item?.operations ?? [], ...item?.history?.groups.flatMap((group) => group.terminals) ?? []].find((operation) => operation.operationId === operationID)?.state;

export function frameFromEnvelope(operationId: string, raw: unknown): ConversationFrame | null {
  const value = raw as Record<string, unknown>;
  const delivery = value?.delivery as Record<string, unknown> | undefined;
  if (typeof delivery?.frame_id !== 'string' || typeof delivery.conversation_id !== 'string'
    || typeof delivery.conversation_sequence !== 'number' || typeof value.schema_version !== 'string') return null;
  return { frame_id: delivery.frame_id, conversation_id: delivery.conversation_id,
    conversation_sequence: delivery.conversation_sequence, operation_id: operationId,
    schema_version: value.schema_version,
    // A live event body is untrusted until the shell reads it field by field; the
    // frame type names the host's event bodies, which the schema_version selects.
    payload: value as unknown as ConversationFramePayload,
    created_at: typeof value.created_at === 'string' ? value.created_at : '' };
}

/** Merge against the current state, then expose only a contiguous extension of
 * the hydration snapshot. Pending frames at/below the snapshot are intentional. */
export function mergeControllerFrames(item: ConversationController, incoming: readonly ConversationFrame[], reproject = false): ConversationController {
  if (incoming.length === 0 && !reproject) return item;
  if (incoming.length > 0 && !reproject
    && incoming.every((frame) => item.frameLog.some((known) => known.frame_id === frame.frame_id))) return item;
  const frames = new Map(item.frameLog.map((frame) => [frame.frame_id, frame]));
  for (const frame of incoming) {
    if (frame.conversation_id !== item.id || frame.conversation_sequence <= item.snapshotSequence) continue;
    frames.set(frame.frame_id, frame);
  }
  const ordered = [...frames.values()].sort((a, b) => a.conversation_sequence - b.conversation_sequence);
  // A paged server read confirms complete public coverage through its scan
  // cursor, including durable rows intentionally removed from the projection.
  // Live-only frames still extend coverage only contiguously beyond that read.
  // Coverage once reached is kept: the frames that proved it may be dropped.
  let through = Math.max(item.snapshotSequence, item.scannedSequence, item.throughSequence);
  for (const frame of ordered) {
    if (frame.conversation_sequence <= through) continue;
    if (frame.conversation_sequence !== through + 1) break;
    through = frame.conversation_sequence;
  }
  const frameLog = retainFrames(ordered, through);
  const visible = frameLog.filter((frame) => frame.conversation_sequence <= through);
  const activeHostOperations = new Set(item.liveOperations.map((operation) => operation.operation_id));
  const history = item.history && historyProjection(item.history, visible);
  const projected = projectConversationFrames(history?.rows ?? [], history?.frames ?? visible, activeHostOperations);
  const byID = new Map(projected.operations.map((op) => [op.operationId, op]));
  const localOperations = item.localOperations.map((op) => {
    const observation = op.operationId === null ? undefined : byID.get(op.operationId);
    if (observation === undefined) return op;
    return { ...op, state: op.state === 'cancelling' && observation.state === 'pending' ? op.state : observation.state };
  });
  const localIDs = new Set(localOperations.map((op) => op.operationId));
  const liveByOperation = new Map(item.liveOperations.map((operation) => [operation.operation_id, operation]));
  const foreign = projected.operations.filter((op) => !localIDs.has(op.operationId)).map((op): LocalOperation => ({
    requestId: op.commandId || op.operationId, operationId: op.operationId, label: op.bindingId || 'Retained operation',
    // Global work is the host's qualified current-activity proof. Durable
    // dispatch rows alone are unresolved history and cannot make Stop live.
    state: op.state !== 'pending' ? op.state : liveByOperation.get(op.operationId)?.state === 'operator_wait'
      ? 'held' : liveByOperation.has(op.operationId) ? 'pending' : 'interrupted',
  }));
  const settled = new Set(projected.operations.filter((op) => op.state !== 'pending').map((op) => op.operationId));
  // The rows are drawn for the head these frames lead to, so a notice folds with the turn that made it an earlier one.
  const coordinate = projected.committedHead !== null && projected.committedHead.generation >= item.coordinate.generation
    ? { ...item.coordinate, ...projected.committedHead } : item.coordinate;
  return { ...item, frameLog, throughSequence: through, localOperations, coordinate,
    operations: [...localOperations, ...foreign], messages: mergeLocalNotices({ ...item, coordinate }, projected.messages,
      [...localOperations, ...foreign].some((op) => ['requested', 'pending', 'cancelling'].includes(op.state))),
    dispatches: item.dispatches.filter((dispatch) => !settled.has(dispatch.operation_id)),
    stale: frameLog.some((frame) => frame.conversation_sequence > through) ? `Waiting for saved frame ${through + 1}.` : null };
}

// History pages only add presentation rows and move their own cursor.
export function prependControllerHistory(item: ConversationController, page: ConversationHistoryPage): ConversationController {
  if (!item.history) return item;
  const history = prependHistory(item.history, page);
  return { ...item, history, messages: mergeControllerFrames({ ...item, history }, [], true).messages };
}

/** The turns whose result is here as a frame. */
export const finishedTurns = (item: ConversationController): ReadonlySet<string> =>
  new Set(item.frameLog.filter((frame) => frame.schema_version === 'gormlin.message.result.v1').map((frame) => frame.operation_id));

/** What the finished turns this page holds weigh, as the host sent them. */
export const turnBytes = (item: ConversationController): number =>
  (item.history?.groups ?? []).reduce((sum, group) => sum + group.bytes, 0) + endedTurnBytes(item.frameLog);

/** Lets go of the finished turns that are older than `items`, the newest ones as the host just read them; `known` are the
 * turns that had ended here before that read. Rows that stay are the same rows, and what went is read again from the cursor. */
export function keepNewestHistory(item: ConversationController, known: ReadonlySet<string>, items: readonly ConversationHistoryItem[], olderCursor: string | undefined): ConversationController {
  if (!item.history) return item;
  const entries = new Set(items.map((turn) => turn.entry_id));
  const newest = new Set(items.flatMap((turn) => [...(turn.entries ?? []).map((entry) => entry.operation_id), ...(turn.terminal_frames ?? []).map((frame) => frame.operation_id)]));
  return mergeControllerFrames({ ...item, history: { ...item.history, groups: item.history.groups.filter((group) => entries.has(group.id)), olderCursor, olderFailure: null },
    frameLog: item.frameLog.filter((frame) => !known.has(frame.operation_id) || newest.has(frame.operation_id)) }, [], true);
}

export function hydrateController(item: ConversationController, reply: ConversationHydrationReply, refreshChoice = true): ConversationController {
  const modelChoice = isQualifiedModelChoice(reply.model_choice, item.id) ? reply.model_choice : null;
  const applyChoice = refreshChoice && modelChoice !== null && modelChoice.revision >= item.modelChoiceRevision;
  const previous = item.history && sameAttachment(item.history.attachment, reply.attachment) ? item.history : null;
  const history = hydrateHistory(reply.history, reply.attachment, reply.pending_frames, previous);
  const completed = new Set(history.groups.flatMap((group) => group.completedMessageIds));
  const terminals = new Map(history.groups.flatMap((group) => group.terminals).map((op) => [op.operationId, op.state]));
  const localOperations = item.localOperations.map((op) => {
    const terminal = op.operationId === null ? undefined : terminals.get(op.operationId);
    if (terminal) return { ...op, state: terminal };
    return op.messageId && completed.has(op.messageId) ? { ...op, state: 'completed' as const } : op;
  });
  const currentFrames = item.frameLog.filter((frame) => frame.conversation_sequence > reply.snapshot_sequence);
  // Live frames can be ahead of this snapshot, with those of ended turns already dropped.
  const covered = item.hydrated && sameAttachment(item.attachment, reply.attachment) ? Math.max(item.throughSequence, reply.snapshot_sequence) : reply.snapshot_sequence;
  const base: ConversationController = { ...item,
    ...(applyChoice && modelChoice ? observedModelChoice(item, modelChoice) : item),
    modelChoiceInitialized: item.modelChoiceInitialized || applyChoice,
    modelChoiceProjectionInvalid: applyChoice ? false : refreshChoice ? true : item.modelChoiceProjectionInvalid,
    modelChoiceEpoch: refreshChoice && !applyChoice && !item.modelChoiceProjectionInvalid ? item.modelChoiceEpoch + 1 : item.modelChoiceEpoch,
    history, frameLog: reply.pending_frames,
    scannedSequence: reply.snapshot_sequence,
    snapshotSequence: reply.snapshot_sequence, throughSequence: covered,
    attachment: reply.attachment, dispatches: (reply.dispatches ?? []).filter((op) => !terminals.has(op.operation_id)).map((op) => ({ ...op, attachment_id: reply.attachment.attachment_id })), localOperations, hydrated: true,
    coordinate: { conversation_id: reply.transcript.conversation_id, standing_agent_id: reply.transcript.standing_agent_id,
      head_id: reply.transcript.head_id, generation: reply.transcript.generation } };
  return mergeControllerFrames(base, currentFrames, true);
}

/** A dormant tab keeps its name, draft and own notices. Its rows and frames are
 * read again when it is opened. */
export function parkController(item: ConversationController): ConversationController {
  if (item.attachment === null && !item.hydrated) return item;
  return mergeControllerFrames({ ...item, attachment: null, history: null, hydrated: false,
    frameLog: [], scannedSequence: 0, snapshotSequence: 0, throughSequence: 0 }, [], true);
}

// A host read can refresh the current default/last-used projection. A response
// started before a local edit or a newer host observation must not undo it.
export function sameModelChoiceObservation(a: ConversationController, b: ConversationController): boolean {
  return a.modelChoiceEpoch === b.modelChoiceEpoch && a.selectedRouteModel === b.selectedRouteModel
    && a.modelChoiceSource === b.modelChoiceSource && a.modelChoiceRevision === b.modelChoiceRevision
    && a.modelChoiceEffort === b.modelChoiceEffort && a.modelChoiceEffortOverride === b.modelChoiceEffortOverride
    && a.modelChoiceEffortSource === b.modelChoiceEffortSource
    && a.modelChoiceWindow === b.modelChoiceWindow
    && a.modelChoiceInheritedEffort === b.modelChoiceInheritedEffort && a.modelChoiceInheritedSource === b.modelChoiceInheritedSource;
}

export function markModelChoiceEditing(item: ConversationController): ConversationController {
  return { ...item, modelChoiceInitialized: true, modelChoiceEpoch: item.modelChoiceEpoch + 1 };
}

export function observedModelChoice(item: ConversationController, choice: ConversationModelChoice): ConversationController {
  return { ...item, selectedRouteModel: choice.route_model, modelChoiceSource: choice.source,
    modelChoiceEffort: choice.effort, modelChoiceEffortOverride: choice.effort_override,
    modelChoiceEffortSource: choice.effort_source, modelChoiceInheritedEffort: choice.inherited_effort,
    modelChoiceInheritedSource: choice.inherited_effort_source === 'agent' ? 'agent' : 'admin', modelChoiceRevision: choice.revision, modelChoiceWindow: choice.window_choice,
    modelChoiceInitialized: true, modelChoiceProjectionInvalid: false };
}
