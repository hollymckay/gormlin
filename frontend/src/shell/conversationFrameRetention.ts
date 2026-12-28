import type { ConversationFrame, ConversationFramePayload } from '../bridge/generated/conversation.gen';
import { SchemaStreamEvent, streamDeltaOf } from '../bridge/streamDeltaClient';
import { object, payload, string } from './conversationFrameBasics';

/*
 * A turn's rows are built from its stream frames only while it runs. Once its
 * result is here the rows come from the result, and the frames are dropped:
 * every reply chunk and tool output of every turn used to stay in the page
 * until the conversation was loaded again, and a page left open ran out of
 * memory. The host drops its own copy at the same point (frame_store.go).
 * Queued work and child results draw nothing: only their place in the sequence counts, which the caller keeps.
 */
const DRAWS_NOTHING = new Set(['gormlin.conversation.work-queued.v1', 'gormlin.conversation.child-result.v1']);

const weighed = new WeakMap<ConversationFrame, number>();
/** What the frames of ended turns weigh, as the host sent them. */
export function endedTurnBytes(frames: readonly ConversationFrame[]): number {
  let total = 0;
  for (const frame of frames) {
    if (frame.schema_version === SchemaStreamEvent) continue;
    let bytes = weighed.get(frame);
    if (bytes === undefined) { bytes = JSON.stringify(frame.payload).length; weighed.set(frame, bytes); }
    total += bytes;
  }
  return total;
}

/** Tool frames already cut down to what toolTimings and computerUseFrameScopes read. */
const slimmed = new WeakSet<ConversationFrame>();

function slimToolFrame(frame: ConversationFrame): ConversationFrame | null {
  if (slimmed.has(frame)) return frame;
  const event = payload(frame); const type = string(event.event_type);
  if (type !== 'tool.started' && type !== 'tool.completed') return null;
  const id = string(streamDeltaOf(event).tool_call_id);
  if (id === '') return null;
  const host = object(event.tool_event);
  const slim: ConversationFrame = { ...frame, payload: { event_type: type, delta: { tool_call_id: id },
    tool_event: { name: string(host.name), tool_call_id: string(host.tool_call_id) } } as unknown as ConversationFramePayload };
  slimmed.add(slim);
  return slim;
}

/** Operations whose rows come from their result (operationRows). One that ended
 * without a kept reply still shows its partial work from its stream frames. */
function settledOperations(frames: readonly ConversationFrame[], through: number): ReadonlySet<string> {
  const settled = new Set<string>();
  for (const frame of frames) {
    if (frame.schema_version !== 'gormlin.message.result.v1' || frame.conversation_sequence > through) continue;
    const result = payload(frame);
    if (result.outcome === 'completed' || result.partial_committed === true) settled.add(frame.operation_id);
  }
  return settled;
}

/** The frames still needed. Only frames at or below `through` are dropped, and
 * the caller keeps `through`, so a dropped frame never reads as a gap. */
export function retainFrames(frames: readonly ConversationFrame[], through: number): readonly ConversationFrame[] {
  const settled = settledOperations(frames, through);
  return frames.flatMap((frame) => {
    if (frame.conversation_sequence <= through && DRAWS_NOTHING.has(frame.schema_version)) return [];
    if (frame.schema_version !== SchemaStreamEvent || frame.conversation_sequence > through || !settled.has(frame.operation_id)) return [frame];
    const slim = slimToolFrame(frame);
    return slim === null ? [] : [slim];
  });
}
