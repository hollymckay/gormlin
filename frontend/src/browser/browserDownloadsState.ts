import type { BrowserControlEvent, BrowserDownload } from './browserClient';

/** The download, find and page-access fields of a control command, present only when given. */
export function chromeOptionsWire(options?: Pick<BrowserControlEvent, 'download_id' | 'query' | 'forward' | 'find_next' | 'origin' | 'permission'>): Pick<BrowserControlEvent, 'download_id' | 'query' | 'forward' | 'find_next' | 'origin' | 'permission'> {
  return {
    ...(options?.origin === undefined ? {} : { origin: options.origin }),
    ...(options?.permission === undefined ? {} : { permission: options.permission }),
    ...(options?.download_id === undefined ? {} : { download_id: options.download_id }),
    ...(options?.query === undefined ? {} : { query: options.query }),
    ...(options?.forward === undefined ? {} : { forward: options.forward }),
    ...(options?.find_next === undefined ? {} : { find_next: options.find_next }),
  };
}

export function formatBytes(bytes: number): string {
  if (bytes < 0) return '';
  if (bytes < 1024) return `${bytes} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let value = bytes / 1024; let unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit += 1; }
  return `${value.toFixed(value >= 10 ? 0 : 1)} ${units[unit]}`;
}

/**
 * Why a download stopped, from CEF's cef_download_interrupt_reason_t
 * (third_party/cef/include/internal/cef_types.h): its groups are file 1-19,
 * network 20-29, server 30-39, user 40-49 and crash 50. The number itself is in
 * the host's "browser download state" log line.
 */
function interruptWords(reason: number): string {
  switch (reason) {
    case 2: return 'Gormlin could not write the file';
    case 3: return 'the disk is full';
    case 7: case 11: case 12: return 'a security check blocked it';
    case 21: return 'the network timed out';
    case 34: case 36: return 'the server refused it';
    case 41: return 'Gormlin closed during the download';
    case 60: return 'the page closed before the file was complete. Download it again from the site'; // Gormlin's own (shim_download.c)
  }
  if (reason >= 1 && reason < 20) return 'the file could not be saved';
  if (reason >= 20 && reason < 30) return 'the network connection failed';
  if (reason >= 30 && reason < 40) return 'the server ended it';
  if (reason >= 40 && reason < 50) return 'it was cancelled';
  if (reason === 50) return 'the browser process ended';
  return 'the reason was not reported';
}

/** The folder part of a saved path (Windows or POSIX separators). */
function savedFolder(path: string): string {
  const cut = Math.max(path.lastIndexOf('/'), path.lastIndexOf('\\'));
  return cut > 0 ? path.slice(0, cut) : '';
}

/** Plain-words status for a row: progress while running, the outcome after. */
export function downloadStatus(d: BrowserDownload): string {
  switch (d.state) {
    case 'awaiting_save_as': return 'Choosing where to save';
    case 'in_progress': {
      const done = formatBytes(d.received_bytes);
      const progress = d.total_bytes > 0 ? `${done} of ${formatBytes(d.total_bytes)} (${Math.min(100, Math.floor((d.received_bytes / d.total_bytes) * 100))}%)` : done;
      return d.paused ? `Paused, ${progress}` : progress;
    }
    case 'complete': {
      const folder = savedFolder(d.path);
      return folder ? `Done, ${formatBytes(d.received_bytes)}, saved in ${folder}` : `Done, ${formatBytes(d.received_bytes)}`;
    }
    case 'cancelled': return 'Cancelled';
    case 'interrupted': return `Failed after ${formatBytes(d.received_bytes)}: ${interruptWords(d.interrupt_reason)}`;
    case 'failed': return `Not saved: ${d.failure || 'the download folder could not take it'}. The folder is set in Admin, General.`;
  }
}
