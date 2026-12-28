import type { TranscriptMessage, TranscriptSegment } from './Transcript';
import { isJobNotice } from './transcriptPresentation';
import './TranscriptMessageActions.css';

/** Parts of a sent message that Edit and resend cannot put back in the composer. */
export interface OmittedParts {
  readonly images: number;
  readonly files: number;
  readonly other: number;
}

/** A branch request from a saved message: copy history through `throughGeneration` into a new conversation. */
export interface TranscriptBranchRequest {
  readonly throughGeneration: number;
  /** Edit and resend: the original text, placed in the new branch's composer (never sent automatically). */
  readonly draft?: string;
  /** Edit and resend: what the original message carried besides text, announced in the new tab. */
  readonly omitted?: OmittedParts;
}

function segmentText(segments: readonly TranscriptSegment<unknown>[]): string[] {
  const parts: string[] = [];
  for (const segment of segments) {
    if (segment.kind === 'text' || segment.kind === 'inbox') parts.push(segment.text);
    if (segment.kind === 'input-item') parts.push(...segmentText(segment.segments));
  }
  return parts;
}

function omittedParts(segments: readonly TranscriptSegment<unknown>[]): OmittedParts {
  let images = 0; let files = 0; let other = 0;
  for (const segment of segments) {
    if (segment.kind === 'image') images += 1;
    else if (segment.kind === 'file') files += 1;
    else if (segment.kind === 'inbox') { images += segment.images.length; files += segment.files?.length ?? 0; }
    else if (segment.kind === 'tool-call') other += 1;
    else if (segment.kind === 'input-item') {
      const nested = omittedParts(segment.segments); images += nested.images; files += nested.files; other += nested.other;
    }
  }
  return { images, files, other };
}

/**
 * Branch from an answer, or edit a sent message and resend it, from a saved
 * exchange. Both create a new conversation beside this one; this conversation
 * is never changed or truncated.
 */
export function TranscriptMessageActions<TToolCall>({ message, onBranch }: {
  readonly message: TranscriptMessage<TToolCall>;
  readonly onBranch?: (request: TranscriptBranchRequest) => void;
}) {
  const generation = message.chronology?.generation;
  if (onBranch === undefined || message.chronology?.source !== 'baseline' || generation === undefined || !Number.isSafeInteger(generation) || generation < 1) return null;
  if (message.role === 'assistant') {
    return <button type="button" className="gormlinTranscript__messageAction" onClick={() => onBranch({ throughGeneration: generation })}
      aria-label={`Branch from this answer: open a new conversation with exchanges 1 to ${generation}`}
      title="Open a new conversation that continues from this answer. This conversation stays as it is.">Branch from here</button>;
  }
  if (message.segments.every(isJobNotice)) return null; // nobody typed it, so there is nothing to edit
  const segments = message.segments as readonly TranscriptSegment<unknown>[];
  const draft = segmentText(segments).join('\n\n');
  const omitted = omittedParts(segments);
  const carried = omitted.images + omitted.files + omitted.other === 0 ? '' : ' Only its text is carried over; the new tab names what was left out.';
  return <button type="button" className="gormlinTranscript__messageAction" onClick={() => onBranch({ throughGeneration: generation - 1, draft, omitted })}
    aria-label={`Edit and resend: open a new conversation before exchange ${generation} with this message ready to edit`}
    title={`Open a new conversation that stops just before this message, with its text in the composer to edit and send.${carried} This conversation stays as it is.`}>Edit and resend</button>;
}
