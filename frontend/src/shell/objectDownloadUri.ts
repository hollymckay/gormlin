import { artifactImageSrc } from './transcriptToolResultParsing';

/** An owned object or legacy artifact reference, as a URL this window (or the LAN view) can load; null for anything else. */
export function safeObjectURI(uri: string | undefined): string | null {
  if (!uri) return null;
  if (/^gormlin-objects:\/\/sha256\/[a-f0-9]{2}\/[a-f0-9]{2}\/[a-f0-9]{64}$/.test(uri)
    || uri.startsWith('gormlin-artifacts://')) return artifactImageSrc(uri);
  return null;
}

/** The download URL of an owned object. A name the object route would refuse is left off, so the file still downloads. */
export function objectDownloadURI(uri: string | undefined, filename = ''): string | null {
  const href = safeObjectURI(uri);
  if (!href || !/^gormlin-objects:\/\/sha256\//.test(uri || '')) return null;
  const download = new URL(href);
  download.searchParams.set('download', '1');
  const base = filename.split('.')[0].toUpperCase();
  if (filename && new TextEncoder().encode(filename).length <= 120 && filename.trim() === filename && !/[\p{Cc}/\\]/u.test(filename)
    && filename !== '.' && filename !== '..' && !filename.endsWith('.')
    && !/^(CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])$/.test(base)) download.searchParams.set('filename', filename);
  return download.href;
}
