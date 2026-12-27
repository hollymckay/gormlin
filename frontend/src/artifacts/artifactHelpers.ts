import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import type { UISurface } from '../bridge/uiEventClient';
import { reportRenderFailure, reportRenderOk } from './artifactFailureGate';
import type { OutageStage } from './artifactFailureGate';
import type { ArtifactReceipt } from './artifactTypes';

/** Where an artifact is drawn: the chat's inline card, the Artifacts stage tab, or the Board's review slot. */
export type ArtifactSurfaceKind = 'chat' | 'artifacts_tab' | 'board_slot';
const UI_SURFACE: Readonly<Record<ArtifactSurfaceKind, UISurface>> = { chat: 'chat', artifacts_tab: 'shell', board_slot: 'board' };

function identity(receipt: ArtifactReceipt): Record<string, string | number> {
  return { id: receipt.id, version: receipt.version, digest: receipt.digest, family: receipt.family, size: receipt.size };
}

/** A preview that could not be drawn, logged per cause as one outage (artifactFailureGate). The caller keeps Download on offer.
 * `stage` is what failed: the host's preview answer (`preview`) or drawing what the host sent (`draw`, the default).
 * A typed host failure (ArtifactHostError) shows the host's own plain sentence, which never carries file content, and
 * keeps its code and cause in diagnostics; anything else shows the generic line. */
export function artifactFailure(receipt: ArtifactReceipt, cause: unknown, surface: ArtifactSurfaceKind = 'chat', stage: OutageStage = 'draw'): string {
  const host = hostFailure(cause);
  const code = host ? host.code : cause instanceof Error ? cause.message || cause.name || 'render_error' : typeof cause === 'string' ? cause : 'render_error';
  // An error that carries a `detail` (the mermaid script failing to load) keeps the underlying reason in the line.
  const reason = host ? host.cause_text || undefined : cause instanceof Error ? (cause as { detail?: unknown }).detail : undefined;
  reportRenderFailure(code, UI_SURFACE[surface], { ...identity(receipt), surface, ...(typeof reason === 'string' ? { detail: reason.slice(0, 200) } : {}) }, stage);
  if (host && host.message) return /download/i.test(host.message) ? host.message : `${host.message} You can still download the file.`;
  return 'This preview could not be shown. You can still download the file.';
}

/** The host's typed failure (bridgeArtifactClient's ArtifactHostError), read by shape so this module needs no import of the client. */
function hostFailure(cause: unknown): { code: string; message: string; cause_text: string } | undefined {
  if (!(cause instanceof Error) || cause.name !== 'ArtifactHostError') return undefined;
  const { code, cause_text } = cause as Error & { code?: unknown; cause_text?: unknown };
  if (typeof code !== 'string' || code === '') return undefined;
  return { code, message: cause.message !== code ? cause.message : '', cause_text: typeof cause_text === 'string' ? cause_text : '' };
}

/** The host answered a preview request: ends the open preview-request outages, and nothing else (an image that failed to load stays failed). */
export function artifactPreviewArrived(): void { reportRenderOk({ stage: 'preview' }); }
/** An image or media element loaded: ends the open outage of that load cause (e.g. `image_load_failed`), and nothing else. */
export function artifactLoaded(cause: string): void { reportRenderOk({ stage: 'draw', cause }); }

const shown = new Set<string>();
/** An artifact is on screen (debug). One line per artifact version, place and form, not one per redraw. */
export function artifactShown(receipt: ArtifactReceipt, surface: ArtifactSurfaceKind, form: string): void {
  const key = `${receipt.digest}:${receipt.version}:${surface}:${form}`;
  if (shown.has(key)) return;
  if (shown.size > 500) shown.clear();
  shown.add(key);
  reportActiveUIEvent({ level: 'debug', event: 'artifact.shown', surface: UI_SURFACE[surface],
    fields: { ...identity(receipt), surface, form } });
}

/**
 * What an artifact frame's contrast pass said (artifactFrameScript): it lifted colors, cleared stale lifts or left
 * elements for its next pass, or its check threw; or the page started or stopped painting its own light body.
 */
export type FrameContrast = { kind: 'lifted'; changed: number; added: number; checked: number; cleared: number; pending: number; drained: boolean; phase: 'load' | 'late'; episode: FrameEpisode }
  | { kind: 'failed'; phase: 'load' | 'late'; message: string; causeClass: string } | { kind: 'page'; light: boolean; html: boolean; start: boolean; flips: number }
  | { kind: 'sheet'; removed: number; gaveUp: boolean }
  | { kind: 'gate'; level: 'warn' | 'debug'; event: 'artifact.frame_messages_dropped' | 'artifact.frame_messages'; cause: string; frame: string; counts: Record<string, number> };

/**
 * A frame's lift reports come in episodes: the first report after 10 s without one starts an episode (info), the rest
 * of it are debug with the running count, so a page that adds dark text forever logs info once (jeff:215).
 */
export type FrameEpisode = { start: boolean; reports: number };
export function frameEpisode(state: { last: number; reports: number }, now: number): FrameEpisode {
  const start = now - state.last >= 10_000; state.last = now; state.reports = start ? 1 : state.reports + 1;
  return { start, reports: state.reports };
}

/**
 * The artifact's page named text or border colors that read below 4.5:1 on the app's surface, and its frame lifted them:
 * info, with the colors this pass added, the total so far, the elements checked, and the phase (late = text the page
 * wrote after it loaded) and the elements still pending (a pass checks at most 3000). A pass that lifted nothing but
 * left elements pending, or finished what an earlier pass left, is info (artifact.contrast_pending; pending=0 means done).
 * Both are info only at the start of an episode (frameEpisode) and debug for the rest of it.
 * Lifts a pass cleared because the page restyled the element are debug. A check that threw is an error with its
 * normalized message (once per class per frame). A page that paints its own light body or html is artifact.frame_page:
 * info at the start of an episode, debug with its flip count after. What the frame's gate (artifactFrameGate) dropped
 * or held back is warn once per flood (artifact.frame_messages_dropped) and a debug count line (artifact.frame_messages).
 * A page that removed the frame's lift stylesheet is info the first time (it was put back) and when the frame stops
 * checking because the page removed it a third time (gave_up); a removal in between is debug.
 */
export function artifactFrameContrast(receipt: ArtifactReceipt, surface: ArtifactSurfaceKind, report: FrameContrast): void {
  if (report.kind === 'gate') {
    reportActiveUIEvent({ level: report.level, event: report.event, surface: UI_SURFACE[surface], cause: report.cause, fields: { ...identity(receipt), surface, frame: report.frame, ...report.counts } });
    return;
  }
  if (report.kind === 'page') {
    reportActiveUIEvent({ level: report.start ? 'info' : 'debug', event: 'artifact.frame_page', surface: UI_SURFACE[surface], cause: !report.light ? 'page_light_body_gone' : report.html ? 'page_paints_own_html_shown_as_authored' : 'page_paints_light_body',
      fields: { ...identity(receipt), surface, light: report.light, own_html: report.html, episode_start: report.start, flips: report.flips } });
    return;
  }
  if (report.kind === 'sheet') {
    reportActiveUIEvent({ level: report.removed === 1 || report.gaveUp ? 'info' : 'debug', event: 'artifact.contrast_sheet_removed', surface: UI_SURFACE[surface],
      cause: report.gaveUp ? 'page_keeps_removing_lift_sheet_checks_stopped' : 'page_removed_lift_sheet_restored', fields: { ...identity(receipt), surface, removed: report.removed, gave_up: report.gaveUp } });
    return;
  }
  if (report.kind === 'failed') {
    reportActiveUIEvent({ level: 'error', event: 'artifact.contrast_check_failed', surface: UI_SURFACE[surface], cause: 'frame_contrast_check_threw',
      fields: { ...identity(receipt), surface, phase: report.phase, cause_class: report.causeClass, message: report.message } });
    return;
  }
  const fields = { ...identity(receipt), surface, added: report.added, changed: report.changed, cleared: report.cleared, checked: report.checked,
    pending: report.pending, drained: report.drained, phase: report.phase, late: report.phase === 'late', episode_start: report.episode.start, episode_reports: report.episode.reports };
  const level = report.episode.start ? 'info' : 'debug';
  if (report.added > 0) reportActiveUIEvent({ level, event: 'artifact.contrast_lifted', surface: UI_SURFACE[surface], cause: 'below_4_5_on_app_surface', fields });
  else if (report.cleared > 0 && report.pending === 0 && !report.drained) reportActiveUIEvent({ level: 'debug', event: 'artifact.contrast_lift_cleared', surface: UI_SURFACE[surface], cause: 'page_restyled_lifted_element', fields });
  else reportActiveUIEvent({ level, event: 'artifact.contrast_pending', surface: UI_SURFACE[surface], cause: report.pending > 0 ? 'pass_budget_3000_elements' : 'pending_checked', fields });
}

/** The operator, or an auto-open for a text artifact, put an artifact in front of the operator (info receipt). */
export function artifactOpened(receipt: ArtifactReceipt, surface: ArtifactSurfaceKind, cause: string): void {
  reportActiveUIEvent({ level: 'info', event: 'artifact.opened', surface: UI_SURFACE[surface], cause,
    ...(receipt.conversation ? { conversation_id: receipt.conversation } : {}), fields: { ...identity(receipt), surface } });
}

/** The operator closed the artifact shown in the Board slot (info receipt); cause says how (close_button, escape). */
export function artifactClosed(receipt: ArtifactReceipt, surface: ArtifactSurfaceKind, cause: string): void {
  reportActiveUIEvent({ level: 'info', event: 'artifact.closed', surface: UI_SURFACE[surface], cause,
    ...(receipt.conversation ? { conversation_id: receipt.conversation } : {}), fields: { ...identity(receipt), surface } });
}

/** Why an artifact did or did not open by itself (debug). */
export function artifactAutoOpenDecision(receipt: ArtifactReceipt, decision: string): void {
  reportActiveUIEvent({ level: 'debug', event: 'artifact.auto_open', surface: 'shell', cause: decision,
    fields: { ...identity(receipt), decision } });
}

/** Who made an artifact, in which run (operation) and when, and its content hash: what lets the operator tell two similar artifacts apart. */
export function artifactProvenance(receipt: ArtifactReceipt): string {
  const when = Date.parse(receipt.created_at);
  const parts = [
    receipt.author_agent ? `by ${receipt.author_agent.replace(/^agent:/, '')}` : '',
    // A record from before artifacts kept their time carries the host's 1970-01-01 sentinel: that is "not known", so no
    // date is shown rather than 12/31/1969.
    Number.isFinite(when) && when > 0 ? new Date(when).toLocaleString() : '',
    receipt.operation_id ? `run ${receipt.operation_id.slice(0, 8)}` : '',
    receipt.digest ? `sha256 ${receipt.digest.slice(0, 8)}` : '',
  ];
  return parts.filter((part) => part !== '').join(' · ');
}

export function formatArtifactSize(size: number): string {
  if (size < 1024) return `${size} B`;
  const units = ['KB', 'MB', 'GB', 'TB']; let value = size / 1024; let index = 0;
  while (value >= 1024 && index < units.length - 1) { value /= 1024; index += 1; }
  return `${value.toFixed(value >= 10 ? 0 : 1)} ${units[index]}`;
}
