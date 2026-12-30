import { sha256 } from '../bridge/browserCrypto';
import { useCallback, useEffect, useState } from 'react';
import { artifactImageSrc } from './transcriptModel';
import { useTranscriptRowCleanup, useTranscriptRowValue } from './TranscriptRowState';

const MAX_IMAGE_BYTES = 32 * 1024 * 1024;
const OBJECT_URI = /^gormlin-objects:\/\/sha256\/([0-9a-f]{2})\/([0-9a-f]{2})\/([0-9a-f]{64})$/;
const SUPPORTED_MEDIA = new Set(['image/png', 'image/jpeg', 'image/gif', 'image/webp']);

export interface VerifiedImageInput {
  readonly uri: string;
  readonly mediaType: string;
  readonly size: number | null;
}

export type VerifiedImageStatus = 'loading' | 'ready' | 'failed';

export interface VerifiedImageState {
  readonly status: VerifiedImageStatus;
  readonly src?: string;
  readonly error?: string;
  readonly reloadKey: number;
  readonly retry: () => void;
  readonly reportDecodeFailure: () => void;
}

function imageError(cause: unknown): string {
  if (cause instanceof Error && cause.message !== '') return cause.message;
  return 'Image could not be verified.';
}

function digestHex(bytes: Uint8Array): string {
  return Array.from(bytes, (value) => value.toString(16).padStart(2, '0')).join('');
}

async function readBounded(response: Response, expectedSize: number): Promise<Uint8Array<ArrayBuffer>> {
  const declaredLength = response.headers.get('content-length');
  if (declaredLength !== null) {
    const length = Number(declaredLength);
    if (!Number.isSafeInteger(length) || length !== expectedSize) {
      throw new Error('Image size did not match the saved object.');
    }
  }
  if (response.body === null) throw new Error('Image body was unavailable.');
  const reader = response.body.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  try {
    while (true) {
      const part = await reader.read();
      if (part.done) break;
      total += part.value.byteLength;
      if (total > expectedSize || total > MAX_IMAGE_BYTES) {
        throw new Error('Image exceeded its saved size.');
      }
      chunks.push(part.value);
    }
  } finally {
    reader.releaseLock();
  }
  if (total !== expectedSize) throw new Error('Image was truncated.');
  const bytes = new Uint8Array(total);
  let offset = 0;
  for (const chunk of chunks) {
    bytes.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return bytes;
}

async function fetchVerifiedImage(input: VerifiedImageInput, signal: AbortSignal): Promise<string> {
  const match = OBJECT_URI.exec(input.uri);
  if (match === null || match[1] !== match[3].slice(0, 2) || match[2] !== match[3].slice(2, 4)) {
    throw new Error('Saved image reference was invalid.');
  }
  if (!SUPPORTED_MEDIA.has(input.mediaType)) throw new Error('Saved image type was unsupported.');
  const expectedSize = input.size;
  if (typeof expectedSize !== 'number' || !Number.isSafeInteger(expectedSize) || expectedSize <= 0 || expectedSize > MAX_IMAGE_BYTES) {
    throw new Error('Saved image size was unavailable.');
  }
  const response = await fetch(artifactImageSrc(input.uri), { signal, cache: 'no-store' });
  if (!response.ok) throw new Error(`Saved image could not be loaded (${response.status}).`);
  const bytes = await readBounded(response, expectedSize);
  const digest = digestHex(await sha256(bytes));
  if (digest !== match[3]) throw new Error('Saved image digest did not match.');
  if (typeof URL === 'undefined' || typeof URL.createObjectURL !== 'function') {
    throw new Error('Image preview was unavailable.');
  }
  const src = URL.createObjectURL(new Blob([bytes], { type: input.mediaType }));
  // Decoded before it is shown, so it is drawn at its size at once. One that cannot be decoded is reported by its <img>.
  const picture = new Image();
  picture.src = src;
  await picture.decode().catch(() => undefined);
  return src;
}

/** Loads immutable object images only after byte-count and SHA-256 checks.
 * Legacy gormlin-artifacts references remain direct previews with no digest
 * claim; the caller reports browser decode failures through the returned hook. */
export function useVerifiedImage(input: VerifiedImageInput): VerifiedImageState {
  const [reloadKey, setReloadKey] = useState(0);
  const [state, setState] = useState<{ status: VerifiedImageStatus; src?: string; error?: string }>({ status: 'loading' });
  const objectReference = OBJECT_URI.test(input.uri);
  const legacyReference = input.uri.startsWith('gormlin-artifacts://');

  const retry = useCallback(() => setReloadKey((value) => value + 1), []);
  const reportDecodeFailure = useCallback(() => setState({ status: 'failed', error: 'The image could not be decoded.' }), []);

  useEffect(() => {
    if (legacyReference) {
      setState({ status: 'ready', src: artifactImageSrc(input.uri) });
      return;
    }
    if (!objectReference) {
      setState({ status: 'failed', error: 'Image reference was unsupported.' });
      return;
    }
    const controller = new AbortController();
    let disposed = false;
    let objectURL: string | undefined;
    setState({ status: 'loading' });
    fetchVerifiedImage(input, controller.signal).then(
      (src) => {
        if (disposed) { URL.revokeObjectURL(src); return; }
        objectURL = src;
        setState({ status: 'ready', src });
      },
      (cause) => {
        if (!disposed && !controller.signal.aborted) setState({ status: 'failed', error: imageError(cause) });
      },
    );
    return () => {
      disposed = true;
      controller.abort();
      if (objectURL !== undefined) URL.revokeObjectURL(objectURL);
    };
  }, [input.mediaType, input.size, input.uri, legacyReference, objectReference, reloadKey]);

  return { ...state, reloadKey, retry, reportDecodeFailure };
}

interface StoredVerifiedImageState extends Omit<VerifiedImageState, 'retry' | 'reportDecodeFailure'> {
  readonly request?: Promise<string>;
}

const STORED_IMAGE_LOADING: StoredVerifiedImageState = { status: 'loading', reloadKey: 0 };
const IMAGE_VERIFICATION_FIELD = 'image.verification';

/** Transcript images keep their verification request and object URL in the
 * per-conversation row store while a virtual row is unmounted. */
export function useStoredVerifiedImage(input: VerifiedImageInput, rowStateKey: string): VerifiedImageState {
  // The verification is a cache of what was fetched for this exact image: keyed by URI plus the declared
  // media type and byte count. Any change reads as unverified, and the old entry's object URL is revoked.
  const identity = JSON.stringify([input.uri, input.mediaType, input.size]);
  const [state, setState] = useTranscriptRowValue<StoredVerifiedImageState>(rowStateKey, IMAGE_VERIFICATION_FIELD, STORED_IMAGE_LOADING, identity);
  const trackCleanup = useTranscriptRowCleanup(rowStateKey, IMAGE_VERIFICATION_FIELD, identity);
  const objectReference = OBJECT_URI.test(input.uri);
  const legacyReference = input.uri.startsWith('gormlin-artifacts://');

  const retry = useCallback(() => setState((current) => ({ status: 'loading', reloadKey: current.reloadKey + 1 })), [setState]);
  const reportDecodeFailure = useCallback(() => {
    trackCleanup(() => undefined, 0);
    setState((current) => ({ status: 'failed', error: 'The image could not be decoded.', reloadKey: current.reloadKey }));
  }, [setState, trackCleanup]);

  useEffect(() => {
    if (state.status !== 'loading' || state.request !== undefined) return;
    trackCleanup(() => undefined, 0);
    if (legacyReference) {
      setState({ status: 'ready', src: artifactImageSrc(input.uri), reloadKey: state.reloadKey });
      return;
    }
    if (!objectReference) {
      setState({ status: 'failed', error: 'Image reference was unsupported.', reloadKey: state.reloadKey });
      return;
    }
    const controller = new AbortController();
    let disposed = false;
    let objectURL: string | undefined;
    const request = fetchVerifiedImage(input, controller.signal);
    setState({ status: 'loading', reloadKey: state.reloadKey, request });
    trackCleanup(() => {
      disposed = true;
      controller.abort();
      if (objectURL !== undefined) URL.revokeObjectURL(objectURL);
    }, input.size ?? 0);
    request.then((src) => {
      objectURL = src;
      if (disposed) { URL.revokeObjectURL(src); return; }
      setState((current) => current.request === request
        ? { status: 'ready', src, reloadKey: state.reloadKey } : current);
    }, (cause: unknown) => {
      if (!disposed && !controller.signal.aborted) setState((current) => current.request === request
        ? { status: 'failed', error: imageError(cause), reloadKey: state.reloadKey } : current);
    });
  }, [input.mediaType, input.size, input.uri, legacyReference, objectReference, setState, state.reloadKey, state.request, state.status, trackCleanup]);

  return { ...state, retry, reportDecodeFailure };
}
