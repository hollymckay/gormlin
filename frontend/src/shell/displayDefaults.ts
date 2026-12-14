import { useEffect, useSyncExternalStore } from 'react';
import type { HostClient } from '../bridge/client';
import type { ConfigView } from '../bridge/configClient';
import { subscribePushedRead } from '../bridge/stateTopic';
import { createUIEventReporter } from '../diagnostic/uiEvent';

/**
 * Operator display defaults owned by the host configuration authority
 * (ConfigView.general.show_thinking_by_default and
 * browser_sidebar_collapsed_by_default). This process-local store reads it when the host is ready,
 * on every pushed config revision, and when Admin applies a General change (refreshDisplayDefaults).
 *
 * null means "not read yet, or this host did not report the field". Consumers
 * keep their built-in behavior for null; they never guess a stored value.
 */
export interface DisplayDefaults {
  readonly showThinkingByDefault: boolean | null;
  readonly browserSidebarCollapsedByDefault: boolean | null;
  readonly browserSearchURLPrefix: string | null;
  readonly browserSidebarWidth: number | null;
  readonly composerHistoryEntries: number | null;
  readonly revision: number | null;
  readonly error: string | null;
}

let current: DisplayDefaults = { showThinkingByDefault: null, browserSidebarCollapsedByDefault: null, browserSearchURLPrefix: null, browserSidebarWidth: null, composerHistoryEntries: null, revision: null, error: null };
const listeners = new Set<() => void>();
let generation = 0;

function publish(next: DisplayDefaults): void {
  current = next;
  listeners.forEach((listener) => listener());
}

// Shares an already parsed authority read with the composer preference reader.
// This keeps file/AI edits live without another periodic configuration query.
export function observeDisplayDefaults(config: ConfigView): void {
  if (current.revision !== null && config.revision < current.revision) return;
  const next: DisplayDefaults = {
    showThinkingByDefault: config.general.show_thinking_by_default,
    browserSidebarCollapsedByDefault: config.general.browser_sidebar_collapsed_by_default,
    browserSearchURLPrefix: config.general.browser_search_url_prefix,
    browserSidebarWidth: config.general.browser_sidebar_width,
    composerHistoryEntries: config.general.composer_history_entries,
    revision: config.revision, error: null,
  };
  if (next.showThinkingByDefault !== current.showThinkingByDefault ||
    next.browserSidebarCollapsedByDefault !== current.browserSidebarCollapsedByDefault ||
    next.browserSearchURLPrefix !== current.browserSearchURLPrefix || next.browserSidebarWidth !== current.browserSidebarWidth ||
    next.composerHistoryEntries !== current.composerHistoryEntries || next.revision !== current.revision || current.error !== null) publish(next);
}

/** Re-read the durable settings. Safe to call from any surface; the newest call wins. */
export async function refreshDisplayDefaults(client: HostClient, reason: string): Promise<void> {
  const attempt = ++generation;
  const reporter = createUIEventReporter((event) => client.uiEvent(event));
  try {
    const config = await client.readConfig();
    if (attempt !== generation) return;
    if (current.revision !== null && config.revision < current.revision) return;
    const next: DisplayDefaults = {
      showThinkingByDefault: config.general.show_thinking_by_default,
      browserSidebarCollapsedByDefault: config.general.browser_sidebar_collapsed_by_default,
      browserSearchURLPrefix: config.general.browser_search_url_prefix,
      browserSidebarWidth: config.general.browser_sidebar_width,
      composerHistoryEntries: config.general.composer_history_entries,
      revision: config.revision,
      error: null,
    };
    const changed = next.showThinkingByDefault !== current.showThinkingByDefault ||
      next.browserSidebarCollapsedByDefault !== current.browserSidebarCollapsedByDefault || next.browserSidebarWidth !== current.browserSidebarWidth ||
      next.composerHistoryEntries !== current.composerHistoryEntries || next.browserSearchURLPrefix !== current.browserSearchURLPrefix || next.revision !== current.revision;
    publish(next);
    if (changed) {
      reporter.report({ level: 'debug', event: 'shell.display_defaults.applied', surface: 'shell', fields: {
        reason, config_revision: next.revision, show_thinking_by_default: next.showThinkingByDefault,
        browser_sidebar_collapsed_by_default: next.browserSidebarCollapsedByDefault,
        browser_sidebar_width: next.browserSidebarWidth, browser_search_url_prefix_configured: Boolean(next.browserSearchURLPrefix) } });
    }
  } catch (cause) {
    if (attempt !== generation) return;
    const message = cause instanceof Error ? cause.message : 'The settings host reply was unavailable.';
    // Keep the last good values; surface the failure instead of dropping it.
    publish({ ...current, error: message });
    reporter.report({ level: 'warn', event: 'shell.display_defaults.read_failed', surface: 'shell', cause: message, fields: { reason } });
  } finally {
    reporter.dispose();
  }
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

/** Current display defaults; re-renders when they change. */
export function useDisplayDefaults(): DisplayDefaults {
  return useSyncExternalStore(subscribe, () => current, () => current);
}

/** Mount once where the host client is known: loads the defaults when the host is ready. */
export function useDisplayDefaultsLoader(client: HostClient, ready: boolean): void {
  useEffect(() => {
    if (!ready) return;
    // Reads now (host ready) and again on every pushed config revision, whichever surface applied it.
    return subscribePushedRead(client, 'config', () => refreshDisplayDefaults(client, 'host_ready'));
  }, [client, ready]);
}
