import { useCallback, useEffect, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { PalaceEmbedderOption, PalaceEmbeddersReply } from '../bridge/generated/providers.gen';

export type { PalaceEmbedderOption };
import { adminErrorText } from './adminErrorText';

/** The seam bounds on the embedder context window (seam.Min/MaxPalaceEmbeddingContextTokens). */
export const EMBEDDING_CONTEXT_MIN = 4096 + 128;
export const EMBEDDING_CONTEXT_MAX = 1 << 20;

export interface EmbedderChoice { readonly account: string; readonly model: string; readonly context: string }

const key = (account: string, model: string): string => `${account}\u0000${model}`;

/** The largest window the chosen model allows: its declared maximum, else the seam bound. */
export function embeddingContextMax(options: readonly PalaceEmbedderOption[] | null, choice: EmbedderChoice): number {
  const option = options?.find((o) => o.account_id === choice.account && o.model === choice.model);
  return option && option.context_tokens > 0 ? Math.min(option.context_tokens, EMBEDDING_CONTEXT_MAX) : EMBEDDING_CONTEXT_MAX;
}

/** '' when the context field is valid for the chosen model, else the reason. Blank means the model maximum. */
export function embeddingContextProblem(context: string, max: number): string {
  if (context === '') return '';
  if (!/^\d+$/.test(context)) return 'Embedding context must be a whole number of tokens, or blank for the model maximum.';
  const n = Number(context);
  if (n < EMBEDDING_CONTEXT_MIN || n > max) return `Embedding context must be between ${EMBEDDING_CONTEXT_MIN} and ${max} tokens for this model.`;
  return '';
}

/** The save-time check: the context field against the chosen model's bound. */
export function embedderDraftProblem(options: readonly PalaceEmbedderOption[] | null, choice: EmbedderChoice): string {
  return embeddingContextProblem(choice.context, embeddingContextMax(options, choice));
}

interface Props {
  readonly client: HostClient;
  readonly choice: EmbedderChoice;
  readonly saved: EmbedderChoice;
  readonly disabled: boolean;
  readonly onChange: (next: EmbedderChoice) => void;
  readonly onOptions: (options: readonly PalaceEmbedderOption[] | null) => void;
}

/**
 * The embedder drop-down: embedding models on the local Ollama and on each
 * OpenAI-compatible account, read from the host. Picking one sets the account
 * and the model together; the context field is bounded by that model's declared
 * window. Listing reaches the network, so it runs once on open and on Refresh.
 */
export function EmbedderPicker({ client, choice, saved, disabled, onChange, onOptions }: Props) {
  const [reply, setReply] = useState<PalaceEmbeddersReply | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const load = useCallback(() => {
    setLoading(true); setError(null);
    client.readPalaceEmbedders().then((next) => { setReply(next); onOptions(next.options); },
      (cause: unknown) => { setError(adminErrorText(cause, 'The embedder list could not be read.')); onOptions(null); })
      .finally(() => setLoading(false));
  }, [client, onOptions]);
  useEffect(() => { load(); }, [load]);
  const options = reply?.options ?? [];
  const listed = options.some((o) => o.account_id === choice.account && o.model === choice.model);
  const max = embeddingContextMax(reply?.options ?? null, choice);
  const problem = embeddingContextProblem(choice.context, max);
  const labels = [...new Set(options.map((o) => o.account_label))];
  const dirty = choice.account !== saved.account || choice.model !== saved.model || choice.context !== saved.context;
  return <div className={`generalPanel__field${dirty ? ' generalPanel__field--dirty' : ''}`} style={{ gridColumn: 'span 6' }}>
    <label className="generalPanel__label" htmlFor="general-embedder-choice">Embedder<span className="generalPanel__dirty" aria-label="Unsaved change" /></label>
    <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
      <select id="general-embedder-choice" className="generalPanel__control" disabled={disabled || loading} value={key(choice.account, choice.model)}
        onChange={(event) => { const [account, model] = event.target.value.split('\u0000'); onChange({ account, model, context: '' }); }}>
        {!listed && <option value={key(choice.account, choice.model)}>{choice.account ? 'Account' : 'Local Ollama'}: {choice.model} (current, not listed)</option>}
        {labels.map((label) => <optgroup key={label} label={label}>{options.filter((o) => o.account_label === label).map((o) =>
          <option key={key(o.account_id, o.model)} value={key(o.account_id, o.model)}>
            {o.model}{o.context_tokens > 0 ? ` · ${o.context_tokens.toLocaleString()} tokens` : ''}{o.verified ? '' : ' · not confirmed as an embedding model'}
          </option>)}</optgroup>)}
      </select>
      <button type="button" disabled={loading} onClick={load}>{loading ? 'Listing…' : 'Refresh'}</button>
    </div>
    <label className="generalPanel__label" htmlFor="general-embedder-context">Embedding context (tokens)</label>
    <input id="general-embedder-context" className="generalPanel__control" inputMode="numeric" disabled={disabled} value={choice.context}
      placeholder={max < EMBEDDING_CONTEXT_MAX ? `model maximum (${max.toLocaleString()})` : 'model maximum'}
      onChange={(event) => onChange({ ...choice, context: event.target.value.trim() })} />
    <span className="generalPanel__help">{problem || `Blank uses the model maximum. Allowed: ${EMBEDDING_CONTEXT_MIN}–${max.toLocaleString()}. Changing the embedder re-embeds every memory on the next index run.`}</span>
    {error && <span className="generalPanel__help" role="alert">{error}</span>}
    {reply?.failures.map((f) => <span className="generalPanel__help" key={f.account_id || f.account_label}>{f.account_label}: not listed ({f.cause})</span>)}
  </div>;
}
