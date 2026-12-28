import { CodedMessage } from '../shell/CodedMessage';
import { useCallback, useLayoutEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { ConfigView } from '../bridge/configClient';
import { createPushedReadController, ReadInvalidated, type PushedReadController } from '../bridge/stateTopic';
import { usePaneRecoveryReader } from '../shell/paneRecovery';
import type { RefreshVisibleView } from '../shell/useHostConnection';
import { adminErrorText } from './adminErrorText';

type Editor = { saved: ConfigView | null; base: ConfigView | null; text: string; resetVersion: number };
const parseLines = (text: string) => text.split(/\r?\n/).map(line => line.trim()).filter(Boolean);
const isDirty = (editor: Editor) => editor.base !== null
  && JSON.stringify(parseLines(editor.text)) !== JSON.stringify(editor.base.review_co_author_lines);

export function ReviewAttributionSettings({ client, visible = true }: {
  readonly client: HostClient; readonly visible?: boolean;
}) {
  const [editor, setEditor] = useState<Editor>({ saved: null, base: null, text: '', resetVersion: 0 });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [readError, setReadError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const controller = useRef<PushedReadController | null>(null);
  const displayed = useRef(visible);
  // Only a successful explicit Save requests reset-on-readback. Recovery never does.
  const resetRequest = useRef(0);
  const pendingReset = useRef(0);

  useLayoutEffect(() => {
    displayed.current = visible;
    if (!visible) controller.current?.invalidate();
  }, [visible]);
  useLayoutEffect(() => {
    const owner = createPushedReadController(client, 'config', async guard => {
      const reset = pendingReset.current;
      pendingReset.current = 0;
      try {
        const next = await client.readConfig();
        guard.check();
        setEditor(previous => {
          if (!guard.isCurrent()) return previous;
          const resetDraft = reset > previous.resetVersion;
          return !resetDraft && isDirty(previous)
            ? { ...previous, saved: next }
            : { saved: next, base: next, text: next.review_co_author_lines.join('\n'), resetVersion: resetDraft ? reset : previous.resetVersion };
        });
        setReadError(previous => guard.isCurrent() ? null : previous);
      } catch (cause) {
        if (!guard.isCurrent()) pendingReset.current = Math.max(pendingReset.current, reset); // for the read that superseded this one
        else {
          setReadError(previous => guard.isCurrent()
            ? adminErrorText(cause, 'Review attribution settings could not be read.') : previous);
          // Fixed cause labels only: original errors remain opaque and propagate below.
          void client.uiEvent({ level: 'error', event: 'pane.read.failed', surface: 'admin', fields: {
            reader: 'admin.review-attribution', epoch: guard.epoch ?? -1,
            selection: 'review-attribution', cause: cause instanceof ReadInvalidated ? 'invalidated' : 'read-refused',
            required: guard.recovery !== undefined,
          } }).catch(() => undefined);
        }
        throw cause;
      }
    }, { isCurrent: () => displayed.current, initialRead: false });
    controller.current = owner;
    return () => { owner.dispose(); if (controller.current === owner) controller.current = null; };
  }, [client]);
  useLayoutEffect(() => {
    if (visible) void controller.current?.refresh().catch(() => undefined);
  }, [client, visible]);
  const refresh = useCallback<RefreshVisibleView>((_epoch, context) => {
    return controller.current?.refresh(context) ?? Promise.reject(new ReadInvalidated());
  }, []);
  const invalidate = useCallback(() => controller.current?.invalidate(), []);
  usePaneRecoveryReader({ id: 'admin.review-attribution', refresh, invalidate, visible });

  const dirty = isDirty(editor);
  const save = async () => {
    if (!editor.base || busy) return;
    setBusy(true); setError(null); setStatus(null);
    try {
      const receipt = await client.applyConfig({ patch: { review_co_author_lines: parseLines(editor.text) } });
      if (receipt.outcome !== 'applied' || receipt.resulting_revision === null) {
        setError((receipt.message || receipt.outcome));
        return;
      }
      const revision = receipt.resulting_revision;
      setStatus(`Review attribution saved at configuration revision ${revision}.`);
      pendingReset.current = ++resetRequest.current;
      try {
        const owner = controller.current;
        if (!owner) throw new ReadInvalidated();
        await owner.refresh();
      } catch (cause) {
        if (cause instanceof ReadInvalidated) return; // a cut read: the next connection reads again
        pendingReset.current = 0;
        setError(`Saved at revision ${revision}, but readback failed: ${adminErrorText(cause, 'the settings could not be read.')}`);
      }
    } catch (cause) {
      setError(adminErrorText(cause, 'Review attribution settings could not be saved.'));
    } finally { setBusy(false); }
  };

  const discard = () => {
    setEditor(previous => previous.saved ? { saved: previous.saved, base: previous.saved,
      text: previous.saved.review_co_author_lines.join('\n'), resetVersion: previous.resetVersion } : previous);
    setError(null); setStatus(null);
  };

  return <div className="adminRuntime__card" aria-labelledby="review-attribution-heading">
    <h2 id="review-attribution-heading">Review commit attribution</h2>
    <p className="adminRuntime__help" title="Add complete Git trailer lines, one per line. Leave the list empty to add no co-author trailer to review commits.">One full Git trailer per line. Empty adds none.</p>
    <label className="adminRuntime__field" htmlFor="review-co-author-lines">Co-author trailer lines
      <textarea id="review-co-author-lines" value={editor.text} onChange={(event) => {
        const text = event.target.value;
        setEditor(previous => ({ ...previous, text })); setStatus(null);
      }} disabled={busy} rows={4} spellCheck={false} placeholder="Co-Authored-By: Name &lt;email@example.com&gt;" />
    </label>
    <p className="adminRuntime__help" title="Use the full form Co-Authored-By: Name &lt;email@example.com&gt;. The operator owns the identity shown in each landed commit.">Use the full form <code>Co-Authored-By: Name &lt;email@example.com&gt;</code>.</p>
    <button type="button" onClick={discard} disabled={busy || !dirty}>Discard</button>
    <button type="button" onClick={() => void save()} disabled={busy || !editor.base || !dirty}>{busy ? 'Saving…' : 'Save attribution'}</button>
    {(error ?? readError) && <p role="alert" className="adminRuntime__cause"><CodedMessage text={error ?? readError ?? ''} /></p>}
    {status && <p role="status" className="adminRuntime__status">{status}</p>}
  </div>;
}
