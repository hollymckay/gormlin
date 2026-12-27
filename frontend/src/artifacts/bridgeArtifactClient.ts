import type { artifactRequests } from '../bridge/artifactClient';
import type { ArtifactFailure, ArtifactsPreviewReply } from '../bridge/generated/artifacts.gen';
import { objectDownloadURI } from '../shell/objectDownloadUri';
import { isArtifactFamily, parseArtifactReceipt } from './artifactTypes';
import type { ArtifactClient, ArtifactPreview, ArtifactQuery, ArtifactReceipt } from './artifactTypes';

type Requests = ReturnType<typeof artifactRequests>;

/** A host refusal or failure with its typed code and the underlying cause. */
export class ArtifactHostError extends Error {
  readonly code: string;
  readonly cause_text: string;
  constructor(failure: ArtifactFailure) {
    super(failure.message || failure.code);
    this.name = 'ArtifactHostError';
    this.code = failure.code;
    this.cause_text = failure.cause ?? '';
  }
}

const PAGE = 100;
const MAX_ROWS = 500;

function receiptOrThrow(value: unknown): ArtifactReceipt {
  const receipt = parseArtifactReceipt(value);
  if (!receipt) throw new ArtifactHostError({ code: 'ERR-ARTIFACT-RECEIPT', message: 'The host returned an artifact record this window does not understand.' });
  return receipt;
}

function toPreview(reply: ArtifactsPreviewReply): ArtifactPreview {
  if (!reply.ok) throw new ArtifactHostError(reply.failure ?? { code: 'ERR-PREVIEW-UNKNOWN', message: 'The preview failed.' });
  const fidelity = reply.fidelity === 'faithful' ? 'faithful' : 'approximate';
  switch (reply.kind) {
    case 'object': return { kind: 'object', uri: reply.uri ?? reply.receipt.uri };
    case 'text': return { kind: 'text', text: reply.text ?? '', truncated: reply.truncated === true, language: reply.language ?? '' };
    case 'pdf': return { kind: 'pdf', page_count: reply.page_count ?? reply.pages.length, first_page: reply.first_page ?? 1, pages: reply.pages };
    case 'spreadsheet':
      return { kind: 'spreadsheet', sheets: reply.sheets, sheet: reply.sheet ?? '', row_offset: reply.row_offset ?? 0, rows: reply.rows, col_count: reply.col_count ?? 0, columns: reply.columns, truncated: reply.truncated === true };
    // The host inlines a document's pictures as data: URIs inside the HTML, so there are no separate images.
    case 'document': return { kind: 'document', html: reply.html ?? '', images: [], fidelity, notes: reply.notes };
    case 'presentation': return { kind: 'presentation', width: reply.width ?? 0, height: reply.height ?? 0, slides: reply.slides, fidelity, notes: reply.notes };
    case 'archive': return { kind: 'archive', entries: reply.entries, total_entries: reply.total_entries ?? reply.entries.length, truncated: (reply.total_entries ?? 0) > reply.entries.length };
    default: return { kind: 'file' };
  }
}

/** The object route accepts any name of at most 120 bytes without a control character, '/' or '\\'. */
export function downloadFileName(name: string): string {
  const bytes = new TextEncoder().encode(name.replace(/[\p{Cc}/\\]/gu, '_').replace(/^ +/, '').replace(/[. ]+$/, '')).slice(0, 120);
  const cleaned = new TextDecoder().decode(bytes).replace(/\uFFFD+$/, '').replace(/[. ]+$/, '');
  const base = cleaned === '' || cleaned === '.' || cleaned === '..' ? 'artifact' : cleaned;
  return /^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\.|$)/i.test(base) ? `_${base}` : base;
}

/** Binds the host's artifact routes to the ArtifactClient the Artifacts views are written against. */
export function bridgeArtifactClient(requests: Requests): ArtifactClient {
  return {
    async list(query: ArtifactQuery) {
      const out: ArtifactReceipt[] = [];
      let cursor: string | undefined;
      do {
        const reply = await requests.listArtifacts({
          ...(query.conversation ? { conversation_id: query.conversation } : {}),
          ...(query.family && isArtifactFamily(query.family) ? { family: query.family } : {}),
          ...(query.search ? { query: query.search } : {}),
          ...(cursor ? { cursor } : {}), limit: PAGE,
        });
        if (!reply.ok) throw new ArtifactHostError(reply.failure ?? { code: 'ERR-ARTIFACT-LIST', message: 'The artifact list could not be read.' });
        for (const receipt of reply.receipts) out.push(receiptOrThrow(receipt));
        cursor = reply.next_cursor || undefined;
      } while (cursor && out.length < MAX_ROWS);
      return out;
    },
    async read(id, version) {
      const reply = await requests.readArtifact(id);
      if (!reply.ok) throw new ArtifactHostError(reply.failure ?? { code: 'ERR-ARTIFACT-READ', message: 'The artifact could not be read.' });
      const wanted = version ? reply.receipts.find((receipt) => receipt.version === version) : reply.receipts[reply.receipts.length - 1];
      if (!wanted) throw new ArtifactHostError({ code: 'ERR-ARTIFACT-NOT-FOUND', message: 'This artifact version no longer exists.' });
      return receiptOrThrow(wanted);
    },
    async preview(receipt, options) {
      return toPreview(await requests.previewArtifact({
        id: receipt.id, version: receipt.version, mode: options?.mode ?? 'full',
        ...(options?.sheet ? { sheet: options.sheet } : {}), ...(options?.row_offset ? { row_offset: options.row_offset } : {}),
        ...(options?.page && options.page > 1 ? { page: options.page } : {}),
      }));
    },
    async openExternal(receipt) {
      const reply = await requests.openArtifactExternal({ id: receipt.id, version: receipt.version });
      if (!reply.ok) throw new ArtifactHostError(reply.failure ?? { code: 'ERR-ARTIFACT-OPEN', message: 'The file could not be opened.' });
    },
    async reveal(receipt) {
      const reply = await requests.revealArtifact({ id: receipt.id, version: receipt.version });
      if (!reply.ok) throw new ArtifactHostError(reply.failure ?? { code: 'ERR-ARTIFACT-OPEN', message: 'The file could not be shown.' });
    },
    downloadHref(receipt) {
      // The existing owned-object download: an app URL in the window, a /lan/objects URL in the LAN view.
      return objectDownloadURI(receipt.uri, downloadFileName(receipt.filename));
    },
  };
}
