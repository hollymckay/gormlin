import type { HeartbeatSchedule, HeartbeatTrigger, HeartbeatTriggerKind, HeartbeatWhileBusy } from '../bridge/generated/heartbeat.gen';

export type TimingKind = 'interval' | 'cron' | 'trigger';
export type HeartbeatTiming = { readonly interval_seconds: number } | { readonly cron: string } | { readonly trigger: HeartbeatTrigger };

export const CRON_SHAPE = 'minute hour day-of-month month day-of-week, e.g. "30 9 * * 1-5" (weekdays 09:30 local time); day-of-week 0-6, 0 = Sunday';

/** The trigger fields as the form holds them; minGap is the text of its number field. */
export interface TriggerDraft { readonly kind: HeartbeatTriggerKind; readonly server: string; readonly uri: string; readonly selector: string; readonly minGap: string; readonly whileBusy: HeartbeatWhileBusy }
export const NEW_TRIGGER: TriggerDraft = { kind: 'mcp_resource', server: '', uri: '', selector: '', minGap: '5', whileBusy: 'drop' };
export const triggerDraftOf = (s: Pick<HeartbeatSchedule, 'trigger'>): TriggerDraft => s.trigger
  ? { kind: s.trigger.kind, server: s.trigger.server, uri: s.trigger.uri, selector: s.trigger.selector ?? '', minGap: String(s.trigger.min_gap_seconds), whileBusy: s.trigger.while_busy ?? 'drop' } : NEW_TRIGGER;

// One boundary: the form yields exactly one of interval_seconds, cron or trigger, or the
// message to show. The host validates the expression itself and its message is shown as-is.
export function timingFromForm(kind: TimingKind, intervalMinutes: string, cron: string, trigger: TriggerDraft = NEW_TRIGGER): HeartbeatTiming | string {
  if (kind === 'trigger') {
    const uri = trigger.uri.trim(); const gap = Number(trigger.minGap);
    if (trigger.minGap.trim() === '' || !Number.isSafeInteger(gap) || gap < 0 || gap > 86400) return 'Enter a gap from 0 to 86400 seconds.';
    if (trigger.kind === 'browser_tab') {
      const selector = trigger.selector.trim();
      if (!uri) return 'Enter the page URL of the tab to watch.';
      if (!selector) return 'Enter the CSS selector of the element whose text is watched.';
      return { trigger: { kind: 'browser_tab', server: '', uri, selector, min_gap_seconds: gap, while_busy: trigger.whileBusy } };
    }
    const server = trigger.server.trim();
    if (!server) return 'Choose the MCP server to listen to.';
    if (!uri) return 'Enter the resource to listen for, exactly as the server lists it.';
    return { trigger: { kind: 'mcp_resource', server, uri, min_gap_seconds: gap, while_busy: trigger.whileBusy } };
  }
  if (kind === 'cron') {
    // Match Go's strings.Fields at the edges too: trim U+0085 but leave U+FEFF for the host to reject.
    const expr = cron.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    return expr ? { cron: expr } : `Enter a cron expression: ${CRON_SHAPE}.`;
  }
  const seconds = Number(intervalMinutes) * 60;
  return Number.isSafeInteger(seconds) && seconds >= 30 && seconds <= 31536000 ? { interval_seconds: seconds } : 'Enter an interval from 0.5 to 525600 minutes.';
}

export const timingKindOf = (s: Pick<HeartbeatSchedule, 'cron' | 'trigger'>): TimingKind => (s.trigger ? 'trigger' : s.cron ? 'cron' : 'interval');

export const timingLabel = (s: Pick<HeartbeatSchedule, 'cron' | 'interval_seconds' | 'trigger'>): string =>
  s.trigger ? (s.trigger.kind === 'browser_tab' ? `When the page ${s.trigger.uri} changes` : `When ${s.trigger.server} reports a change`) : s.cron ? `Cron ${s.cron} (local time)` : `Every ${(s.interval_seconds ?? 0) / 60} minutes`;

/** The saved trigger settings in words, for the schedule row's secondary detail. */
export const triggerRules = (t: HeartbeatTrigger): string =>
  `${t.min_gap_seconds > 0 ? `At most once every ${t.min_gap_seconds} seconds` : 'No minimum gap between runs'}. If the agent is busy: ${t.while_busy === 'hold' ? 'it gets the change at its next tool call' : 'it is skipped'}.`;