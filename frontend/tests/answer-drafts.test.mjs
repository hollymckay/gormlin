import test from 'node:test';
import assert from 'node:assert/strict';
import React, { act } from 'react';
import { createRoot } from 'react-dom/client';
import { JSDOM } from 'jsdom';
import { createIsolatedVite } from './fixtures/isolatedVite.mjs';

const server = await createIsolatedVite();
const { AskUserDialog } = await server.ssrLoadModule('/src/shell/AskUserDialog.tsx');
const { Schema } = await server.ssrLoadModule('/src/bridge/schemas.ts');
test.after(() => server.close());

function dialogRoot(t) {
  const dom = new JSDOM('<!doctype html><div id="root"></div>');
  const globals = { window: dom.window, document: dom.window.document, HTMLElement: dom.window.HTMLElement,
    Node: dom.window.Node, requestAnimationFrame: (f) => setTimeout(f, 0), cancelAnimationFrame: clearTimeout,
    IS_REACT_ACT_ENVIRONMENT: true };
  const prior = Object.fromEntries(Object.keys(globals).map((key) => [key, Object.getOwnPropertyDescriptor(globalThis, key)]));
  for (const [key, value] of Object.entries(globals)) Object.defineProperty(globalThis, key, { configurable: true, value });
  const root = createRoot(document.getElementById('root'));
  t.after(async () => {
    await act(async () => root.unmount());
    dom.window.close();
    for (const [key, descriptor] of Object.entries(prior)) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else delete globalThis[key];
    }
  });
  return root;
}

const button = (label) => [...document.querySelectorAll('button')].find((node) => node.textContent === label);
const click = (label) => act(async () => button(label).click());

async function typedDialog(root, suggested_answer, answerAskUser) {
  let question = { question_id: 'A', question: 'First?', freeform_only: true, options: [], suggested_answer };
  let push;
  const client = {
    async askUserPending() { return [question]; },
    subscribeEvents(callback) { push = callback; return () => {}; },
    diagnostics: { warn() {} },
    answerAskUser,
  };
  await act(async () => root.render(React.createElement(AskUserDialog, { client, enabled: true })));
  return () => {
    question = { ...question, question_id: 'B', question: 'Second?', suggested_answer: 'Second draft' };
    push({ schema_version: 'gormlin.state.changed.v1', payload: { topic: 'ask_user.pending', scope: 'global', sequence: 1 } });
  };
}

// A refused draft can be corrected, but uncertain delivery permits only the same command.
test('a host refusal unlocks the draft and a timeout preserves the retry', async (t) => {
  const answers = [];
  await typedDialog(dialogRoot(t), 'Draft', async (answer) => {
    answers.push(answer);
    if (answers.length === 1) throw { schema_version: Schema.BridgeError, code: 'invalid-answer', delivery: 'uncertain', message: 'Correct your answer.' };
    throw { code: 'reply-timeout', delivery: 'uncertain', message: 'Timed out.' };
  });
  await click('Send answer');
  assert.equal(document.querySelector('textarea').disabled, false, 'refused draft must be editable');
  assert.equal(document.querySelector('textarea').value, 'Draft');
  assert.equal(button('Dismiss').disabled, false);
  assert.match(document.querySelector('[role="alert"]').textContent, /Correct your answer\./);
  await click('Send answer');
  assert.ok(answers[1].command_id);
  assert.notEqual(answers[1].command_id, answers[0].command_id);
  assert.equal(document.querySelector('textarea').disabled, true);
  await click('Retry same answer');
  assert.deepEqual(answers[2], answers[1]);
});

// An oversized multibyte draft stays editable without a host round trip.
test('typed answers are bounded by sent bytes', async (t) => {
  const answers = [];
  await typedDialog(dialogRoot(t), '界'.repeat(3000), async (answer) => { answers.push(answer); });
  await click('Send answer');
  assert.equal(answers.length, 0, 'oversized answer must not reach the host');
  assert.equal(document.querySelector('textarea').disabled, false);
  assert.equal(document.querySelector('[role="alert"]').textContent,
    'Your answer is too long to send: at most 8192 bytes, and some characters take more than one. Shorten it and send again.');
});

// Late speech and errors from a withdrawn question cannot change its successor.
test('dictation stops when the pending question changes', async (t) => {
  const root = dialogRoot(t);
  const instances = [];
  window.SpeechRecognition = class {
    start() { instances.push(this); }
    abort() { this.aborted = true; }
  };
  const next = await typedDialog(root, '');
  // JSDOM lacks attachEvent, which React's legacy input fallback calls on focus.
  t.mock.method(window.HTMLTextAreaElement.prototype, 'focus', () => {});
  await click('Dictate answer');
  const [first] = instances;
  const result = { results: [[{ transcript: 'spoken' }]] };
  await act(async () => first.onresult(result));
  assert.equal(document.querySelector('textarea').value, 'spoken');
  await act(async () => next());
  await act(async () => { first.onresult(result); first.onerror(); });
  assert.equal(document.querySelector('textarea').value, 'Second draft');
  assert.equal(document.querySelector('[role="alert"]'), null);
  assert.equal(first.aborted, true);
});
