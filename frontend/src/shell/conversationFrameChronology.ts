import type { ShellMessage } from './transcriptModel';
import type { TranscriptChronology } from './Transcript';

interface Group { rows: ShellMessage[]; chronology?: TranscriptChronology; index: number }

function outcomeState(row: ShellMessage): string | undefined {
  const segment = row.segments.find((part) => part.kind === 'tool-call');
  return segment?.kind === 'tool-call' && segment.toolCall.kind === 'outcome'
    ? segment.toolCall.outcome : undefined;
}

function terminalError(row: ShellMessage): boolean {
  if (row.notice !== undefined || row.segments.length !== 1) return false;
  const segment = row.segments[0];
  return segment.kind === 'tool-call' && segment.toolCall.kind === 'typed-error';
}

function palaceNotice(row: ShellMessage): boolean {
  return row.segments.some((segment) => segment.kind === 'tool-call' && segment.toolCall.kind === 'palace-context-notice');
}

function groups(rows: readonly ShellMessage[]): Group[] {
  const result = new Map<string, Group>();
  rows.forEach((row, index) => {
    const key = row.chronology?.groupId ?? `untracked:${index}`;
    const group = result.get(key) ?? { rows: [], chronology: row.chronology, index };
    group.rows.push(row); result.set(key, group);
  });
  return [...result.values()];
}

function compareRetained(a: Group, b: Group): number {
  const as = a.chronology?.sequence; const bs = b.chronology?.sequence;
  if (as !== undefined && bs !== undefined && as !== bs) return as - bs;
  return a.index - b.index;
}

function retainedBeforeBaseline(retained: Group, baseline: Group): boolean {
  const retainedGeneration = retained.chronology?.generation;
  const baselineGeneration = baseline.chronology?.generation;
  if (retainedGeneration !== undefined && baselineGeneration !== undefined) {
    // A turn that is not read from history yet has the generation it began at, which is also that of a notice from just before it.
    const notice = retained.rows[0].notice;
    if (retainedGeneration === baselineGeneration && notice) {
      return Date.parse(notice.occurrences[notice.occurrences.length - 1]?.observed_at ?? '') < Date.parse(baseline.chronology?.createdAt ?? '');
    }
    return retainedGeneration < baselineGeneration;
  }
  const retainedSequence = retained.chronology?.sequence;
  const baselineSequence = baseline.chronology?.sequence;
  return retainedSequence !== undefined && baselineSequence !== undefined && retainedSequence < baselineSequence;
}

/** Terminal evidence for a committed partial belongs beside its durable entry.
 * Operation identity is the join key; message text and wall-clock time are not. */
export function joinCommittedEvidence(base: readonly ShellMessage[], retained: readonly ShellMessage[]): {
  baseline: ShellMessage[]; unmatched: ShellMessage[];
} {
  const baseGroups = groups(base);
  const retainedGroups = groups(retained);
  const byOperation = new Map<string, Group[]>();
  for (const group of retainedGroups) {
    const operation = group.chronology?.operationId;
    if (!operation) continue;
    const matches = byOperation.get(operation) ?? [];
    matches.push(group); byOperation.set(operation, matches);
  }
  const matched = new Set<Group>();
  const baseline: ShellMessage[] = [];
  for (const group of baseGroups) {
    const operation = group.chronology?.operationId;
    const evidenceGroups = operation ? byOperation.get(operation) ?? [] : [];
    // Saved content is authoritative for a committed operation. Its retained
    // Frames contribute terminal evidence and missing delivered controls, never
    // another accepted input or assistant partial.
    const committedOutcome = group.rows.map(outcomeState).find((state) => state !== undefined && state !== 'completed');
    const controls = new Set(group.rows.flatMap((row) => row.segments.flatMap((segment) => segment.kind === 'inbox' ? segment.itemIDs : [])));
    const evidenceRows = evidenceGroups.flatMap((evidence) => evidence.rows).flatMap((row) => {
      if (outcomeState(row) !== undefined || terminalError(row) || palaceNotice(row)) return [row];
      const segments = row.segments.filter((segment) => {
        if (segment.kind !== 'inbox' || segment.itemIDs.every((id) => controls.has(id))) return false;
        for (const id of segment.itemIDs) controls.add(id);
        return true;
      });
      return segments.length ? [{ ...row, segments }] : [];
    }).map((row): ShellMessage => {
      const segment = row.segments[0];
      if (committedOutcome === undefined || !terminalError(row) || segment.kind !== 'tool-call'
        || segment.toolCall.kind !== 'typed-error') return row;
      const error = segment.toolCall;
      return { ...row, segments: [{ ...segment, toolCall: { kind: 'outcome', outcome: committedOutcome,
        detail: `Terminal outcome: ${committedOutcome}. ${error.code}${error.message ? `: ${error.message}` : ''}`,
        error, historical: error.historical } }] };
    });
    const retainedOutcomes = new Set(evidenceRows
      .map(outcomeState).filter((state): state is string => state !== undefined));
    const retainedTerminalError = evidenceRows.some(terminalError);
    // The committed transcript records an outcome label, while retained
    // terminal evidence can carry its cause. Keep the richer joined row once.
    const savedRows = group.rows.filter((row) => {
      const state = outcomeState(row);
      return state === undefined || (!retainedOutcomes.has(state)
        && !(state === 'failed' && retainedTerminalError));
    });
    const added = evidenceGroups.some((evidence) => !matched.has(evidence)) ? evidenceRows : [];
    const controlsBeforeReply = added.filter((row) => outcomeState(row) === undefined && !terminalError(row) && !palaceNotice(row))
      .map((row) => ({ ...row, chronology: group.chronology ?? row.chronology }));
    const terminal = added.filter((row) => outcomeState(row) !== undefined || terminalError(row) || palaceNotice(row));
    const firstAssistant = savedRows.findIndex((row) => row.role === 'assistant');
    const split = firstAssistant < 0 ? savedRows.length : firstAssistant;
    baseline.push(...savedRows.slice(0, split), ...controlsBeforeReply, ...savedRows.slice(split), ...terminal);
    for (const evidence of evidenceGroups) matched.add(evidence);
  }
  const unmatched = retainedGroups.filter((group) => !matched.has(group)).flatMap((group) => group.rows);
  return { baseline, unmatched };
}

/** Completed durable entries omit an explicit `completed` outcome row. Any
 * non-completed durable outcome is represented as a typed outcome segment. */
export function hasLaterCompletedBaseline(rows: readonly ShellMessage[], generation: number | undefined): boolean {
  if (generation === undefined) return false;
  return groups(rows).some((group) => {
    if (group.chronology?.generation === undefined || group.chronology.generation <= generation) return false;
    return !group.rows.some((row) => row.segments.some((segment) => segment.kind === 'tool-call'
      && segment.toolCall.kind === 'outcome' && segment.toolCall.outcome !== 'completed'));
  });
}

export function mergeChronologyGroups(base: readonly ShellMessage[], retained: readonly ShellMessage[]): ShellMessage[] {
  const baseGroups = groups(base);
  const retainedGroups = groups(retained).sort(compareRetained);
  if (baseGroups.length === 0) return retainedGroups.flatMap((group) => group.rows);
  const merged: ShellMessage[] = [];
  let retainedIndex = 0;
  for (const baseGroup of baseGroups) {
    while (retainedIndex < retainedGroups.length && retainedBeforeBaseline(retainedGroups[retainedIndex], baseGroup)) {
      merged.push(...retainedGroups[retainedIndex].rows); retainedIndex += 1;
    }
    merged.push(...baseGroup.rows);
  }
  while (retainedIndex < retainedGroups.length) { merged.push(...retainedGroups[retainedIndex].rows); retainedIndex += 1; }
  return merged;
}
