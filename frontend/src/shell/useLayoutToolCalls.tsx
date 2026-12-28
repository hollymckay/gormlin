import { useCallback } from 'react';
import { toolCallStatus } from './layoutTranscriptPresentation';
import type { TranscriptToolCallSegment } from './Transcript';
import type { TranscriptToolCallContext } from './Transcript';
import type { ShellToolCall } from './transcriptModel';
import type { SendAgainAction } from './messageActions';
import { ToolCallRow } from './ToolCallRow';
import { TranscriptErrorRow } from './TranscriptErrorRow';
import { TranscriptLocalNotice } from './TranscriptLocalNotice';
import { stateFor } from '../state-vocab';
import { PlanCard } from './PlanCard';
import { planStructureOf, planTextOf } from './planToolArguments';
import { browserNavigationPresentation } from './browserNavigationPresentation';
import { toolResultPresentation } from './toolResultPresentation';
import { BackgroundRowAction } from './RunInBackground';
import { FOREGROUND_JOB_TOOLS } from './backgroundCallsModel';

function toolInputText(value: unknown): string {
  if (typeof value === 'string') return value;
  try { return JSON.stringify(value, null, 2) ?? ''; } catch { return String(value); }
}

export function useLayoutToolCalls(configHoldCleared = false, onSendAgain?: SendAgainAction) {
  const renderToolCall = useCallback(
    (segment: TranscriptToolCallSegment<ShellToolCall>, context?: TranscriptToolCallContext) => {
      if (segment.kind !== 'tool-call') return null;
      const toolCall = segment.toolCall;
      if (toolCall.kind === 'palace-context-notice') {
        return <TranscriptLocalNotice kind="info" message={toolCall.message} />;
      }
      if (toolCall.kind === 'typed-error') {
        // A model choice can clear a stale configuration hold without a new
        // assistant turn. Keep the failed receipt available, but stop showing
        // it as the current problem as soon as the picker is ready again.
        const historical = toolCall.historical || (configHoldCleared && toolCall.code === 'ERR-CONFIG-STALE');
        return <TranscriptErrorRow error={historical ? { ...toolCall, historical: true } : toolCall}
          context={context} onSendAgain={onSendAgain} rowStateKey={context?.rowStateKey ?? segment.id} />;
      }
      if (toolCall.kind === 'outcome' && toolCall.outcome === 'failed') return <TranscriptErrorRow error={toolCall}
        context={context} onSendAgain={onSendAgain} rowStateKey={context?.rowStateKey ?? segment.id} />;
      if (toolCall.kind === 'live-tool-call' && toolCall.status !== 'error') {
        // The plan tool has its own card; a refused call falls through to the ordinary row.
        const planText = toolCall.name === 'plan' ? planTextOf(toolCall.arguments) : null;
        if (planText !== null) return <PlanCard toolCallId={toolCall.toolCallId} planText={planText} declared={planStructureOf(toolCall.arguments)} rowStateKey={context?.rowStateKey ?? segment.id} />;
      }
      const browserReceipt = toolCall.kind === 'live-tool-call' ? toolCall.navigationReceipt : undefined;
      const browserPresentation = browserReceipt === undefined ? undefined : browserNavigationPresentation(browserReceipt);
      const human = toolCall.kind === 'live-tool-call' ? toolResultPresentation(toolCall) : undefined;
      const status = browserPresentation !== undefined ? stateFor(browserPresentation.status)
        : human?.stateWord === 'denied' ? stateFor('denied') : human?.movedToBackground ? stateFor('accepted')
          : human?.stillRunning ? stateFor('running') : toolCallStatus(toolCall, human?.observedStatus);
      const stoppedOutcome = toolCall.kind === 'outcome' && (toolCall.outcome === 'cancelled' || toolCall.outcome === 'interrupted');
      // Copy policy: a tool with no result yet shows only its state word, not
      // an invented summary sentence.
      const name = toolCall.kind === 'live-tool-call' ? toolCall.name : stoppedOutcome ? '' : toolCall.outcome;
      const detail = browserPresentation?.detail ?? (toolCall.kind === 'live-tool-call' ? (toolCall.errorMessage ?? toolCall.result ?? toolCall.note ?? '') : toolCall.error ? JSON.stringify(toolCall.error, null, 2) : toolCall.detail);
      // One caption builder (toolResultPresentation) for live and replayed cards; the
      // host's raw action/target text is only a fallback when no arguments were recorded.
      const callSummary = toolCall.kind === 'live-tool-call' && !human?.hostQualified && toolCall.arguments === undefined && (toolCall.action || toolCall.target)
        ? `${toolCall.action ?? ''}${toolCall.action && toolCall.target ? ' ' : ''}${toolCall.target ?? ''}` : undefined;
      const summary = callSummary ?? browserPresentation?.detail ?? human?.summary ?? (stoppedOutcome ? 'Stopped.' : toolCall.kind === 'outcome' ? toolCall.detail.split('\n', 1)[0] : detail);
      const stateWord = stoppedOutcome ? 'Stopped.' : browserPresentation?.stateWord ?? human?.stateWord ?? status.word;
      const durationMs = toolCall.kind === 'live-tool-call' ? toolCall.durationMs : undefined;
      const live = toolCall.kind === 'live-tool-call' && toolCall.status === 'running' && !human?.movedToBackground ? toolCall : undefined;
      const contextMenuInput = toolCall.kind === 'live-tool-call' ? toolInputText(toolCall.arguments) : undefined;
      const contextMenuOutput = toolCall.kind === 'live-tool-call'
        ? toolInputText(toolCall.errorMessage ?? toolCall.result ?? '') : undefined;
      return (
        <ToolCallRow
          status={status}
          name={name}
          summary={summary}
          detail={detail}
          stateWord={stateWord}
          durationMs={durationMs}
          startedAt={toolCall.kind === 'live-tool-call' ? toolCall.startedAt : undefined}
          completedAt={toolCall.kind === 'live-tool-call' ? toolCall.completedAt : undefined}
          running={live !== undefined}
          toolCallId={toolCall.kind === 'live-tool-call' ? toolCall.toolCallId : undefined}
          {...(toolCall.kind === 'live-tool-call' ? { arguments: toolCall.arguments } : {})}
          contextMenuInput={contextMenuInput}
          contextMenuOutput={contextMenuOutput}
          blocks={toolCall.kind === 'live-tool-call' ? toolCall.blocks : undefined}
          resultMetadata={toolCall.kind === 'live-tool-call' ? toolCall.resultMetadata : undefined}
          originalResult={toolCall.kind === 'live-tool-call' ? toolCall.originalResult : undefined}
          structuredContent={toolCall.kind === 'live-tool-call' ? toolCall.structuredContent : undefined}
          historyRef={toolCall.kind === 'live-tool-call' ? toolCall.historyRef : undefined}
          action={toolCall.kind === 'live-tool-call' && FOREGROUND_JOB_TOOLS.has(toolCall.name) ? <BackgroundRowAction toolCall={toolCall} /> : undefined}
          spokenState={stoppedOutcome ? 'Stopped.' : human?.movedToBackground ? 'moved to the background' : undefined}
          conversationId={context?.conversationId}
          rowStateKey={context?.rowStateKey ?? segment.id}
        />
      );
    },
    [configHoldCleared, onSendAgain],
  );

  return renderToolCall;
}
