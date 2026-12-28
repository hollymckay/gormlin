import type { ConversationFrame } from '../bridge/generated/conversation.gen';
import { Schema } from '../bridge/schemas';
import type { ComposerOperationState } from './composerTypes';
import { appendInboxFrame, missingInboxFrameRows, workingResponseContent } from './transcriptInbox';
import type { InboxItem } from '../bridge/conversationInboxClient';
import { inboxInputRows } from './transcriptInboxInput';
import { contentRows, responseRows, transcriptProvenance } from './transcriptCanonical';
import {
  appendProviderTextDelta, observeProviderTextPhase, appendThinkingDelta, browserNavigationReceipt, contentText, liveToolCallRow, outcomeRow,
  pendingAssistantRow, resultBlocks, resultMetadata, originalResultRef, structuredResultContent, typedErrorOf, typedErrorRow,
  isComputerUseTool,
  mergeLiveToolCallStart, withLiveToolCallNote, withLiveToolCallOutcome, type ShellMessage,
} from './transcriptModel';
import type { TranscriptChronology } from './Transcript';
import { appliedAgentDefinition } from './AppliedAgentInstructions';
import { hasLaterCompletedBaseline, joinCommittedEvidence, mergeChronologyGroups } from './conversationFrameChronology';
import { computerUseFrameScopes, computerUsePresentation, hasComputerUseWork } from './computerUsePresentation';
import { frameChronology, historicalFailure, object, payload, stableRows, string, terminalState, type ObjectValue } from './conversationFrameBasics';
import { streamTextDeltas } from './conversationStreamDelta';
import { SchemaStreamEvent, streamDeltaOf } from '../bridge/streamDeltaClient';
import { withGeneratedImages } from './generatedImage';
import { CONTEXT_NOTICE_SCHEMA, contextNoticeRow, contextNoticeRows } from './contextOverflowNotice';
import { markedHistoryRef } from './historyResultExpand';
import { toolTimings, turnTimings, withRowTimes, withToolAndTurnTimings } from './conversationFrameTiming';

export interface ProjectedOperation {
  readonly operationId: string;
  readonly state: ComposerOperationState;
  readonly bindingId: string;
  readonly commandId: string;
}
export interface ConversationProjection {
  readonly messages: readonly ShellMessage[];
  readonly operations: readonly ProjectedOperation[];
  readonly committedHead: { readonly head_id: string; readonly generation: number } | null;
}
/** Gives each shortened output of a finished turn its "Show full output" source. */
function withSavedRefs(rows: readonly ShellMessage[], conversationId: string): ShellMessage[] {
  return rows.map((row) => ({ ...row, segments: row.segments.map((segment) => {
    if (segment.kind !== 'tool-call' || segment.toolCall.kind !== 'live-tool-call') return segment;
    const historyRef = markedHistoryRef(segment.toolCall.resultMetadata, conversationId);
    return historyRef === undefined ? segment : { ...segment, toolCall: { ...segment.toolCall, historyRef } };
  }) }));
}
/** Project one operation in isolation. Text equality is never an identity or
 * dedupe signal: two requests or two text blocks may intentionally be equal. */
function operationRows(frames: readonly ConversationFrame[], activeHostOperations: ReadonlySet<string>,
  observedComputerCalls: ReadonlySet<string> | undefined): {
  rows: ShellMessage[]; operation: ProjectedOperation; head: ConversationProjection['committedHead'];
} {
  const id = frames[0].operation_id;
  const acceptedFrame = frames.find((frame) => frame.schema_version === 'gormlin.message.accepted.v1');
  const resultFrame = frames.find((frame) => frame.schema_version === 'gormlin.message.result.v1');
  const errorFrame = frames.find((frame) => frame.schema_version === 'gormlin.message.error.v1');
  const orphanReleasedFrame = frames.find((frame) => frame.schema_version === Schema.OrphanReleased);
  const nativeAbandonedFrame = frames.find((frame) => frame.schema_version === Schema.NativeOrphanAbandoned);
  const accepted = acceptedFrame === undefined ? {} : payload(acceptedFrame);
  const chronology = frameChronology(frames, id);
  const result = resultFrame === undefined ? null : payload(resultFrame);
  const computerUse = observedComputerCalls !== undefined || hasComputerUseWork(result?.response, result?.working_turns);
  const state = orphanReleasedFrame !== undefined || nativeAbandonedFrame !== undefined ? 'interrupted'
    : result === null ? (errorFrame === undefined ? 'pending' : 'failed') : terminalState(result.outcome);
  const headID = string(result?.conversation_head_id); const generation = result?.conversation_generation;
  const committedHead = result !== null && (state === 'completed' || result.partial_committed === true)
    && headID !== '' && typeof generation === 'number' ? { head_id: headID, generation } : null;
  const operation: ProjectedOperation = {
    operationId: id, state, commandId: string(accepted.command_id),
    bindingId: string(object(accepted.selected_binding).model_binding_id),
  };
  const rows = accepted.state === 'accepted' ? stableRows(inboxInputRows(accepted.inbox_items, accepted.input, contentRows, chronology.provenance), `frame-${id}-user`, chronology) : [];
  if (result !== null && (state === 'completed' || result.partial_committed === true)) {
    const presentation = computerUsePresentation(workingResponseContent(result.working_turns) ?? result.response,
      result.working_turns, result.final_assistant_report, state, computerUse, observedComputerCalls);
    const response = withSavedRefs(responseRows(presentation.content, id), frames[0].conversation_id);
    if (computerUse) rows.push(...stableRows(missingInboxFrameRows(frames, [...rows, ...response]), `frame-${id}-controls`, chronology));
    rows.push(...stableRows(response.length > 0 ? response : state === 'completed' && !computerUse
      ? [outcomeRow('completed', 'Completed with no response content.')] : [], `frame-${id}-answer`, chronology));
    rows.push(...stableRows(contextNoticeRows(frames), `frame-${id}-context`, chronology));
    if (state !== 'completed') {
      const error = typedErrorOf(result);
      const detail = error === null ? `Terminal outcome: ${state}.`
        : `Terminal outcome: ${state}. ${error.code}${error.message === '' ? '' : `: ${error.message}`}`;
      rows.push(...stableRows([outcomeRow(state, detail, false, error ?? undefined)], `frame-${id}-outcome`, chronology));
    }
    return { rows, operation, head: committedHead };
  }

  const partial: ShellMessage[] = [];
  let assistant: number | null = null;
  const tools = new Map<string, number>();
  const hiddenToolIDs = new Set<string>();
  const withdrawn = new Set<number>(); // status cards closed without text: a stopped turn's compaction
  const assistantIndex = (): number => {
    if (assistant === null) { assistant = partial.length; partial.push(pendingAssistantRow()); }
    return assistant;
  };
  // Each partial row remembers the frame that made it, so a tool call or reply chunk shows its own time.
  const born: string[] = []; let current = '';
  const noteBorn = () => { while (born.length < partial.length) born.push(current); };
  for (const frame of frames) {
    noteBorn(); current = frame.created_at;
    if (frame.schema_version === 'gormlin.conversation.inbox.changed.v1') {
      const item = payload(frame).item as InboxItem | undefined;
      if (item) { appendInboxFrame(partial, item); assistant = null; }
      continue;
    }
    const notice = frame.schema_version === CONTEXT_NOTICE_SCHEMA ? contextNoticeRow(frame) : null;
    if (notice !== null) { partial.push(notice); assistant = null; continue; }
    if (frame.schema_version !== SchemaStreamEvent) continue;
    const event = payload(frame);
    const delta = streamDeltaOf(event);
    const type = string(event.event_type);
    if (type === 'content.delta' || type === 'reasoning.delta') {
      if (computerUse) continue;
      const index = assistantIndex();
      for (const part of streamTextDeltas(event, type)) {
        if (type === 'content.delta') {
          if (part.text === '') {
            if (part.phase !== undefined) partial[index] = observeProviderTextPhase(partial[index], part.itemId, part.phase);
          } else partial[index] = appendProviderTextDelta(partial[index], part.text, part.itemId, part.phase);
        } else if (part.text !== '') partial[index] = appendThinkingDelta(partial[index], part.text);
      }
      if (type === 'content.delta') partial[index] = withGeneratedImages(partial[index], delta);
    } else if (type === 'tool.started') {
      const toolID = string(delta.tool_call_id);
      if (toolID === '') continue;
      if (hiddenToolIDs.has(toolID)) continue;
      const name = string(delta.name) || 'unknown tool';
      if (isComputerUseTool(name)) { hiddenToolIDs.add(toolID); continue; }
      if (mergeLiveToolCallStart(partial, tools, toolID, {
        name, arguments: delta.arguments, action: string(delta.action), target: string(delta.target),
      })) continue;
      tools.set(toolID, partial.length);
      partial.push(liveToolCallRow(toolID, name, delta.arguments, delta.status === true, string(delta.action), string(delta.target)));
      assistant = null;
    } else if (type === 'tool.progress') {
      const toolID = string(delta.tool_call_id); const index = tools.get(toolID);
      if (hiddenToolIDs.has(toolID)) continue;
      if (index !== undefined) partial[index] = withLiveToolCallNote(partial[index], toolID, string(delta.note));
    } else if (type === 'tool.completed') {
      const toolID = string(delta.tool_call_id);
      if (toolID === '') continue;
      if (hiddenToolIDs.has(toolID) || isComputerUseTool(string(delta.name))) continue;
      let index = tools.get(toolID);
      if (index === undefined) {
        index = partial.length; tools.set(toolID, index);
        partial.push(liveToolCallRow(toolID, 'unknown tool (missing start)', undefined));
        assistant = null;
      }
      if (delta.status === true && delta.result == null && delta.error == null) withdrawn.add(index);
      const error = typedErrorOf(delta.error);
      const observedContent = delta.result ?? object(delta.error).content;
      const duration = typeof delta.duration_ms === 'number' ? delta.duration_ms : undefined;
      partial[index] = withLiveToolCallOutcome(partial[index], toolID, {
        status: error === null ? 'done' : 'error',
        result: error === null && delta.result != null ? contentText(delta.result) : undefined,
        errorMessage: error?.message, durationMs: duration,
        blocks: observedContent != null ? resultBlocks(observedContent) : [],
        resultMetadata: resultMetadata(delta),
        originalResult: originalResultRef(delta),
        structuredContent: structuredResultContent(delta),
        navigationReceipt: error === null ? browserNavigationReceipt(delta.result) : undefined,
      });
    }
  }
  // A provider stream can complete before the host starts or finishes its
  // tools. Only the enclosing operation's durable terminal record ends them.
  const turnEnded = orphanReleasedFrame !== undefined || nativeAbandonedFrame !== undefined || result !== null || errorFrame !== undefined;
  if (turnEnded || !activeHostOperations.has(id)) {
    for (const [toolID, index] of tools) {
      const running = partial[index].segments.some((segment) => segment.kind === 'tool-call'
        && segment.toolCall.kind === 'live-tool-call' && segment.toolCall.status === 'running');
      if (running) partial[index] = withLiveToolCallOutcome(partial[index], toolID, {
        status: 'unobserved', note: turnEnded ? 'No tool result before the turn ended.' : undefined,
      });
    }
  }
  noteBorn();
  rows.push(...withRowTimes(stableRows(partial, `frame-${id}-partial`, chronology), born).filter((_, index) => !withdrawn.has(index)));
  const error = typedErrorOf(result?.error == null ? (errorFrame === undefined ? undefined : payload(errorFrame)) : result);
  if (nativeAbandonedFrame !== undefined || orphanReleasedFrame !== undefined) {
    rows.push(...stableRows([outcomeRow('interrupted', 'Local turn stopped.')], `frame-${id}-local-stop`, chronology));
  } else if (state === 'held') {
    // Only a limit the person set, or a goal that is not active, holds a turn
    // now; the code and cause stay in the row's details, not the sentence.
    const limit = error?.code === 'ERR-REQUEST-LIMIT' || error?.code === 'ERR-TIME-LIMIT' || error?.code === 'ERR-MONEY-LIMIT';
    const detail = limit
      ? 'A limit you set was reached, so the next request was not sent.'
      : error?.code === 'ERR-GOAL-NOT-ACTIVE'
        ? 'The next request was not sent because its goal is not active; it starts when the goal is resumed.'
        : 'The next request was not sent.';
    rows.push(...stableRows([outcomeRow('held', detail, false, error?.code === 'ERR-REQUEST-LIMIT' ? undefined : error ?? undefined)], `frame-${id}-hold`, chronology));
  } else {
    // A stopped or interrupted turn ends in an outcome, not a failure row; an
    // interruption keeps its typed error as the cause shown beside the outcome.
    if ((state === 'cancelled' || state === 'interrupted') && result !== null) {
      const detail = error === null
        ? `Terminal outcome: ${state}.`
        : `${error.code}${error.message === '' ? '' : `: ${error.message}`}`;
      rows.push(...stableRows([outcomeRow(state, detail, false, state === 'interrupted' ? error ?? undefined : undefined)], `frame-${id}-outcome`, chronology));
    } else if (error !== null) rows.push(...stableRows([typedErrorRow(error.code, error.message, error.causeType, error.cause, error.references)], `frame-${id}-error`, chronology));
    else if (result !== null) rows.push(...stableRows([outcomeRow(state, `Terminal outcome: ${state}.`)], `frame-${id}-outcome`, chronology));
  }
  return { rows, operation, head: committedHead };
}

type OperationProjection = ReturnType<typeof operationRows>;
const settledTurns = new WeakMap<ConversationFrame, { readonly frames: readonly ConversationFrame[]; readonly computerCalls: string; readonly projection: OperationProjection }>();

/** The rows of a turn that has its result are made once and then shared, with their times on them. Every pushed frame
 * projects the whole chat again, and the page's remembered callbacks each hold the chat of the render they were made in:
 * with new rows each time, every one of them held its own copy of all the text. */
function turnRows(frames: readonly ConversationFrame[], activeHostOperations: ReadonlySet<string>,
  observedComputerCalls: ReadonlySet<string> | undefined): OperationProjection {
  const result = frames.find((frame) => frame.schema_version === 'gormlin.message.result.v1');
  if (result === undefined) return operationRows(frames, activeHostOperations, observedComputerCalls);
  const computerCalls = observedComputerCalls === undefined ? '' : [...observedComputerCalls].join();
  const known = settledTurns.get(result);
  if (known !== undefined && known.computerCalls === computerCalls && known.frames.length === frames.length
    && known.frames.every((frame, index) => frame === frames[index])) return known.projection;
  const made = operationRows(frames, activeHostOperations, observedComputerCalls);
  const projection = { ...made, rows: withToolAndTurnTimings(made.rows, toolTimings(frames),
    turnTimings(new Map([[frames[0].operation_id, frames]]), activeHostOperations)) };
  settledTurns.set(result, { frames, computerCalls, projection });
  return projection;
}

/** One projection for live delivery, replay and hydration. Callers retain an
 * immutable transcript baseline and a deduped, ordered frame log, buffering
 * sequence gaps before this function. No paid work or external state here. */
export function projectConversationFrames(
  baseMessages: readonly ShellMessage[], orderedFrames: readonly ConversationFrame[],
  activeHostOperations: ReadonlySet<string> = new Set(),
): ConversationProjection {
  const byOperation = new Map<string, ConversationFrame[]>();
  const seen = new Set<string>();
  for (const frame of orderedFrames) {
    if (seen.has(frame.frame_id)) continue;
    seen.add(frame.frame_id);
    // Work input and child results retain sequence/ack coverage without
    // becoming a provider turn or a held composer operation.
    if (frame.schema_version === 'gormlin.conversation.work-queued.v1' ||
        frame.schema_version === 'gormlin.conversation.child-result.v1') continue;
    const frames = byOperation.get(frame.operation_id) ?? [];
    frames.push(frame); byOperation.set(frame.operation_id, frames);
  }
  const retained: ShellMessage[] = []; const operations: ProjectedOperation[] = [];
  const computerUseOperations = computerUseFrameScopes(orderedFrames);
  let committedHead: ConversationProjection['committedHead'] = null;
  for (const frames of byOperation.values()) {
    const projected = turnRows(frames, activeHostOperations, computerUseOperations.get(frames[0].operation_id));
    retained.push(...projected.rows); operations.push(projected.operation);
    if (projected.head !== null && (committedHead === null || projected.head.generation > committedHead.generation)) committedHead = projected.head;
  }
  const historical = new Set<string>();
  let laterCompleted = false;
  for (let index = operations.length - 1; index >= 0; index--) {
    const operation = operations[index];
    const chronology = retained.find((row) => row.chronology?.operationId === operation.operationId)?.chronology;
    if (operation.state === 'failed' && (laterCompleted || hasLaterCompletedBaseline(baseMessages, chronology?.generation))) historical.add(operation.operationId);
    if (operation.state === 'completed') laterCompleted = true;
  }
  const presented = retained.map((row) => historical.has(row.chronology?.operationId ?? '') ? historicalFailure(row) : row);
  // Durable partial rows already occupy their operation's baseline position.
  // Attach terminal evidence there by operation identity; only unmatched
  // frames use retained chronology to merge against the saved transcript.
  const baseline = laterCompleted ? baseMessages.map(historicalFailure) : baseMessages;
  const joined = joinCommittedEvidence(baseline, presented);
  const timed = withToolAndTurnTimings(mergeChronologyGroups(joined.baseline, joined.unmatched), toolTimings(orderedFrames), turnTimings(byOperation, activeHostOperations));
  return { messages: timed, operations, committedHead };
}
