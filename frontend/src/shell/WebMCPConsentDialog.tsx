import { CodedMessage } from './CodedMessage';
import { useCallback, useEffect, useRef, useState } from 'react';
import { Modal } from '../primitives/modal/Modal';
import { AnnotationChips } from '../browser/WebMCPChips';
import { useWebMCP } from '../browser/useWebMCPState';
import { webmcpFailure } from '../bridge/webmcpClient';
import type { WebMCPConsentAnswer, WebMCPConsentDecision as WebMCPDecision, WebMCPPendingConsent } from '../bridge/generated/webmcp.gen';
import './WebMCPConsentDialog.css';

/**
 * A page's tool wants to run for the agent. Host-authored facts come first; everything the
 * site wrote sits in its own labelled block. The buttons answer, and Escape answers Not now:
 * that refuses this call and remembers nothing. While an answer is being sent, or is waiting
 * to be retried, Escape does nothing. Clicking outside never answers. The prompt has no time
 * limit; it stays until it is answered or the agent's call is stopped.
 */
export function WebMCPConsentDialog() {
  const view = useWebMCP();
  const consents = view?.state?.consents ?? [];
  const active: WebMCPPendingConsent | undefined = consents[0];
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [retained, setRetained] = useState<WebMCPConsentAnswer | null>(null);
  const intro = useRef<HTMLParagraphElement>(null);
  const consentId = active?.consent_id;

  useEffect(() => { setRetained(null); setError(null); setBusy(false); }, [consentId]);

  const send = useCallback(async (answer: WebMCPConsentAnswer) => {
    if (!view || busy) return;
    setBusy(true); setRetained(answer); setError(null);
    try {
      await view.client.answerWebMCPConsent(answer);
      setRetained(null);
    } catch (cause) {
      const failure = webmcpFailure(cause);
      // A closed prompt cannot be retried; the refresh below drops it.
      if (failure.cause === 'consent_closed') setRetained(null);
      setError(failure.text);
    } finally {
      setBusy(false);
      await view.refresh();
    }
  }, [busy, view]);
  const choose = (decision: WebMCPDecision) => {
    if (!active || retained) return;
    void send({ consent_id: active.consent_id, command_id: crypto.randomUUID(), decision });
  };

  if (!active) return null;
  const { tool } = active;
  const origin = active.origin || '(no origin)';
  return <Modal open onClose={() => choose('deny_once')} hideCloseButton title="Allow this site tool to run?" initialFocusRef={intro} className="webmcpConsent">
    <p ref={intro} tabIndex={-1} className="webmcpConsent__intro">
      An agent wants to use a tool offered by a website in your browser. Nothing runs until you choose.
    </p>
    {consents.length > 1 && <p className="webmcpConsent__queued">Request 1 of {consents.length}</p>}
    <dl className="webmcpConsent__facts">
      <dt>Site</dt><dd><code>{origin}</code></dd>
      <dt>Tool</dt><dd><code>{tool.name}</code> ({tool.kind})</dd>
      <dt>Tab</dt><dd><code>{active.tab_id}</code></dd>
      <dt>Conversation</dt><dd><code>{active.conversation_id}</code></dd>
    </dl>
    <AnnotationChips annotations={tool.annotations} />
    {tool.annotations.consequential && <p className="webmcpConsent__note">The site calls this tool consequential, so you are asked every time.</p>}
    {active.changed_fields.length > 0 && <p className="webmcpConsent__warn" role="note">
      This tool changed since you allowed it: {active.changed_fields.join(', ')}.</p>}
    <section className="webmcpConsent__input" aria-label="What the agent will send">
      <h3>What the agent will send ({active.input_bytes} bytes)</h3>
      <pre tabIndex={0}>{active.input_preview}</pre>
      {active.input_preview_clipped && <p className="webmcpConsent__note">Shortened here; the tool receives the whole input.</p>}
    </section>
    <section className="webmcpConsent__site" aria-label="Written by the site">
      <h3>Written by the site</h3>
      {tool.title && <p><strong>Title</strong> {tool.title}</p>}
      <p><strong>Description</strong> {tool.description}{tool.description_clipped ? ' (shortened)' : ''}</p>
      {active.page_title && <p><strong>Page</strong> {active.page_title}</p>}
    </section>
    <p className="webmcpConsent__timer">The agent waits for your answer. If its call is stopped first, nothing is remembered.</p>
    {error && <p className="webmcpConsent__error" role="alert"><CodedMessage text={error} /></p>}
    <div className="webmcpConsent__actions">
      {retained ? <button type="button" className="webmcpConsent__primary" disabled={busy} onClick={() => void send(retained)}>Retry same answer</button> : <>
        <button type="button" className="webmcpConsent__primary" disabled={busy} onClick={() => choose('allow_once')}>Allow once</button>
        {active.always_offered && <button type="button" disabled={busy} onClick={() => choose('allow_always')}>Always allow on {origin}</button>}
        <button type="button" disabled={busy} onClick={() => choose('deny_once')}>Not now</button>
        <button type="button" className="webmcpConsent__deny" disabled={busy} onClick={() => choose('deny')} aria-describedby="webmcp-deny-note">Deny</button>
        <span id="webmcp-deny-note" className="webmcpConsent__denyNote">Deny is remembered for this site and tool.</span>
      </>}
    </div>
  </Modal>;
}
