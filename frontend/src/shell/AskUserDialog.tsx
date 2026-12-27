import { CodedMessage } from './CodedMessage';
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { isObject, stringValue } from '../bridge/clientTypes';
import { Schema } from '../bridge/schemas';
import { createPushedReadController, type PushedReadController } from '../bridge/stateTopic';
import type { HostClient } from '../bridge/client';
import type { AskUserAnswer, AskUserQuestion } from '../bridge/askUserClient';
import { Modal } from '../primitives/modal/Modal';
import { initialMcpDraft, McpFormFields, mcpDraftValues, type McpDraft } from './AskUserMcpForm';
import './AskUserDialog.css';

type Mode = 'options' | 'typed';
type Dictation = { start(): void; abort(): void; lang: string; onresult: ((event: { results: ArrayLike<ArrayLike<{ transcript: string }>> }) => void) | null; onerror: (() => void) | null };
type SpeechWindow = Window & { SpeechRecognition?: new () => Dictation; webkitSpeechRecognition?: new () => Dictation };
const messageOf = (error: unknown): string =>
  stringValue(isObject(error) ? error.message : undefined) ?? 'The question host could not be reached.';

// A question's first paragraph is the heading; the rest keeps its lines and indents below it.
const splitQuestion = (question: string): readonly [string, string] => {
  const text = question.replace(/\r\n?/g, '\n').replace(/^(?:[^\S\n]*\n)+/, '').trimEnd();
  const gap = /\n(?:[^\S\n]*\n)+/.exec(text);
  return gap ? [text.slice(0, gap.index), text.slice(gap.index + gap[0].length)] : [text, ''];
};

/** The agent's questions and an MCP server's questions share this one card. */
export function AskUserDialog({ client, enabled, onOpenLink }: { readonly client: HostClient; readonly enabled: boolean; readonly onOpenLink?: (url: string) => void }) {
  const [questions, setQuestions] = useState<readonly AskUserQuestion[]>([]);
  const [selected, setSelected] = useState<readonly number[]>([]);
  const [mode, setMode] = useState<Mode>('options');
  const [text, setText] = useState('');
  const [draft, setDraft] = useState<McpDraft>({});
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [retained, setRetained] = useState<AskUserAnswer | null>(null);
  const [canDictate, setCanDictate] = useState(false);
  const intro = useRef<HTMLParagraphElement>(null);
  const textInput = useRef<HTMLTextAreaElement | HTMLInputElement | null>(null);
  const active = questions[0];
  const dictation = useRef<{ questionId: string; recognition: Dictation | null } | null>(null);
  useLayoutEffect(() => {
    if (!active) return;
    dictation.current = { questionId: active.question_id, recognition: null };
    return () => {
      const recognition = dictation.current?.recognition;
      dictation.current = null;
      recognition?.abort();
    };
  }, [active?.question_id]);
  const server = active?.mcp_server;
  const exact = active?.exact_effect;
  const reader = useRef<PushedReadController | null>(null);
  const refresh = useCallback(async () => {
    try { await reader.current?.refresh(); }
    catch { /* Keep the last observed questions; the bridge logged the cause. */ }
  }, []);
  useEffect(() => {
    if (!enabled) { setQuestions([]); return; }
    const controller = createPushedReadController(client, 'ask_user.pending', async (guard) => {
      const pending = await client.askUserPending();
      guard.check();
      setQuestions((current) => guard.isCurrent() ? pending : current);
    });
    reader.current = controller;
    return () => { reader.current = null; controller.dispose(); };
  }, [client, enabled]);
  useEffect(() => {
    setSelected([]); setMode(active?.freeform_only ? 'typed' : 'options'); setText(active?.secret ? '' : active?.suggested_answer ?? '');
    setDraft(initialMcpDraft(active)); setRetained(null); setError(null);
  }, [active?.question_id]);
  useEffect(() => {
    const speech = window as SpeechWindow;
    setCanDictate(Boolean(speech.SpeechRecognition || speech.webkitSpeechRecognition));
  }, []);

  const send = useCallback(async (answer: AskUserAnswer): Promise<boolean> => {
    if (busy || !active || answer.question_id !== active.question_id) return false;
    setBusy(true); setRetained(answer); setError(null);
    try {
      await client.answerAskUser(answer);
      setRetained(null);
      if (active.secret) setText('');
      await refresh();
      return true;
    } catch (cause) {
      if (isObject(cause) && cause.schema_version === Schema.BridgeError && stringValue(cause.code) && cause.code !== 'malformed-reply') {
        setRetained(null);
      }
      setError(messageOf(cause));
      return false;
    }
    finally { setBusy(false); }
  }, [active, busy, client, refresh]);
  const submit = (outcome: AskUserAnswer['outcome'], exactChoice?: 0 | 1) => {
    if (!active || retained) return;
    if (exact) {
      if (outcome === 'dismissed' || exactChoice !== undefined) {
        void send({ question_id: active.question_id, command_id: crypto.randomUUID(), outcome,
          ...(exactChoice === undefined ? {} : { selected: [exactChoice] }) });
      }
      return;
    }
    if (server) {
      let values: ReturnType<typeof mcpDraftValues>['values'] | undefined;
      if (outcome === 'submitted' && !active.url) {
        const form = mcpDraftValues(active, draft);
        if (form.problem) { setError(form.problem); return; }
        values = form.values;
      }
      const link = outcome === 'submitted' ? active.url : undefined;
      void send({ question_id: active.question_id, command_id: crypto.randomUUID(), outcome, ...(values ? { values } : {}) })
        .then((sent) => { if (sent && link) onOpenLink?.(link); });
      return;
    }
    const sentText = active.secret ? text : text.trim();
    if (outcome === 'typed' && new TextEncoder().encode(sentText).byteLength > 8192) {
      setError('Your answer is too long to send: at most 8192 bytes, and some characters take more than one. Shorten it and send again.');
      return;
    }
    const answer: AskUserAnswer = { question_id: active.question_id, command_id: crypto.randomUUID(), outcome,
      ...(outcome === 'selected' ? { selected } : {}), ...(outcome === 'typed' ? { text: sentText } : {}) };
    void send(answer);
  };
  const stop = async () => {
    if (!active || busy) return;
    setBusy(true); setError(null);
    try { await client.cancel(active.operation_id); await refresh(); }
    catch (cause) { setError(messageOf(cause)); }
    finally { setBusy(false); }
  };
  const dictate = () => {
    const speech = window as SpeechWindow;
    const Constructor = speech.SpeechRecognition || speech.webkitSpeechRecognition;
    const session = dictation.current;
    if (!Constructor || !session || session.questionId !== active?.question_id) return;
    const questionId = session.questionId;
    const recognition = new Constructor();
    const previous = session.recognition;
    session.recognition = recognition;
    previous?.abort();
    const current = () => dictation.current?.questionId === questionId && dictation.current.recognition === recognition;
    recognition.lang = navigator.language;
    recognition.onresult = (event) => {
      if (!current()) return;
      const spoken = event.results[0]?.[0]?.transcript?.trim();
      if (spoken) setText((current) => current ? `${current} ${spoken}` : spoken);
      textInput.current?.focus();
    };
    recognition.onerror = () => {
      if (current()) setError('Voice input could not start. You can type or use device dictation.');
    };
    try { recognition.start(); } catch { recognition.onerror(); }
  };
  if (!active) return null;
  const locked = busy || retained !== null;
  const [heading, details] = splitQuestion(active.question);
  return <Modal open onClose={() => submit('dismissed')} closeLabel="Dismiss question" title={heading} initialFocusRef={intro} className="askUserDialog">
    <p ref={intro} tabIndex={-1} className="askUserDialog__intro">{exact
      ? 'Review the complete action below. Approval applies once to only this action and does not change your permissions.'
      : server
      ? active.url ? `The MCP server “${server}” asks you to open this link. It opens in Gormlin's Browser only if you choose Open link.`
        : `Asked by the MCP server “${server}” during a tool call. Your answer goes to that server, not to the agent.`
      : active.secret
        ? 'Your answer goes directly to the provider for this question. It is hidden while you type and is not saved as a tool result.'
        : active.freeform_only ? 'Type your answer, or dismiss this question.'
          : 'Choose an answer. Nothing is selected yet. You can type your own answer or dismiss this question.'}</p>
    {details && <p className="askUserDialog__details">{details}</p>}
    {questions.length > 1 && <p className="askUserDialog__queued">Question 1 of {questions.length}</p>}
    {exact && <pre className="askUserDialog__url">{exact}</pre>}
    {server && active.url && <p className="askUserDialog__url">{active.url}</p>}
    {server && !active.url && <McpFormFields question={active} draft={draft} disabled={locked}
      onChange={(name, value) => setDraft((current) => ({ ...current, [name]: value }))} />}
    {!exact && !server && !active.freeform_only && <fieldset className="askUserDialog__choices" disabled={locked}>
      <legend>{active.multiple ? 'Choose one or more' : 'Choose one'}</legend>
      {active.options.map((option, index) => <label key={`${active.question_id}:${index}`} className="askUserDialog__choice">
        <input type={active.multiple ? 'checkbox' : 'radio'} name={`ask-user-${active.question_id}`} checked={mode === 'options' && selected.includes(index)} onChange={() => {
          setMode('options'); setSelected((current) => active.multiple
            ? current.includes(index) ? current.filter((value) => value !== index) : [...current, index]
            : [index]);
        }} />
        <span><strong>{option.label}</strong>{option.description && <small>{option.description}</small>}</span>
      </label>)}
    </fieldset>}
    {!exact && !server && !active.freeform_only && <button type="button" className="askUserDialog__typeChoice" aria-pressed={mode === 'typed'} onClick={() => { setMode('typed'); setSelected([]); requestAnimationFrame(() => textInput.current?.focus()); }} disabled={locked}>Type your own</button>}
    {!exact && !server && mode === 'typed' && <div className="askUserDialog__freeText"><label htmlFor="ask-user-text">Your answer</label>{active.secret
      ? <input id="ask-user-text" type="password" ref={(node) => { textInput.current = node; }} value={text} onChange={(event) => setText(event.target.value)} autoComplete="off" spellCheck={false} maxLength={8192} disabled={locked} />
      : <textarea id="ask-user-text" ref={(node) => { textInput.current = node; }} value={text} onChange={(event) => setText(event.target.value)} maxLength={8192} rows={3} disabled={locked} />}
      {canDictate && !active.secret && <button type="button" onClick={dictate} disabled={locked}>Dictate answer</button>}
    </div>}
    {error && <p className="askUserDialog__error" role="alert"><CodedMessage text={error} /></p>}
    <div className="askUserDialog__actions">
      {retained ? <button type="button" className="askUserDialog__primary" onClick={() => {
        const link = server && retained.outcome === 'submitted' ? active.url : undefined;
        void send(retained).then((sent) => { if (sent && link) onOpenLink?.(link); });
      }} disabled={busy}>Retry same answer</button>
        : server ? <button type="button" className="askUserDialog__primary" onClick={() => submit('submitted')} disabled={busy || (Boolean(active.url) && !onOpenLink)}>{active.url ? 'Open link' : 'Send answer'}</button>
          : exact ? <button type="button" className="askUserDialog__primary" onClick={() => submit('selected', 0)} disabled={busy}>Approve this action</button>
          : <button type="button" className="askUserDialog__primary" onClick={() => submit(mode === 'typed' ? 'typed' : 'selected')} disabled={busy || (mode === 'typed' ? active.secret ? text.length === 0 : !text.trim() : selected.length === 0)}>Send answer</button>}
      {exact && <button type="button" onClick={() => submit('selected', 1)} disabled={locked}>Deny</button>}
      {server && <button type="button" onClick={() => submit('declined')} disabled={locked}>Decline</button>}
      <button type="button" onClick={() => submit('dismissed')} disabled={locked}>Dismiss</button>
      <button type="button" className="askUserDialog__stop" onClick={() => void stop()} disabled={busy}>Stop agent</button>
    </div>
  </Modal>;
}
