// Jobs must show a command's result only under the task that issued it.
import assert from 'node:assert/strict';
import test, { after } from 'node:test';
import { JSDOM } from 'jsdom';
import { createServer } from 'vite';

const dom = new JSDOM('<!doctype html><div id="root"></div>', { pretendToBeVisual: true, url: 'http://localhost/' });
for (const key of ['window', 'document', 'Node', 'HTMLElement', 'Event', 'navigator', 'MutationObserver']) {
  Object.defineProperty(globalThis, key, { configurable: true, value: dom.window[key] });
}
globalThis.IS_REACT_ACT_ENVIRONMENT = true;
const vite = await createServer({ configFile: false, server: { middlewareMode: true }, appType: 'custom', logLevel: 'silent' });
after(async () => { await vite.close(); dom.window.close(); });
const React = await import('react');
const { act } = React;
const { createRoot } = await import('react-dom/client');
const { useDAGTaskActions } = await vite.ssrLoadModule('/src/control-plane/useDAGTaskActions.ts');
const { DAGJobsTaskDetails } = await vite.ssrLoadModule('/src/control-plane/DAGJobsTaskDetails.tsx');

async function issueBoth(t) {
  const calls = [];
  const client = { controlDAG(command) {
    const reply = Promise.withResolvers();
    calls.push({ command, ...reply });
    return reply.promise;
  } };
  const tasks = [['A', 'running'], ['B', 'failed']].map(([id, state]) => ({
    task_id: id, state, spec: { key: id, depends_on: [] }, current_attempt_id: id,
    attempts: [{ attempt_id: id, state, child: {}, dependencies: [], results: [] }],
  }));
  const run = { run_id: 'run', tasks };
  function Jobs() {
    const taskActions = useDAGTaskActions(client, async () => {});
    return tasks.map((task) => React.createElement(DAGJobsTaskDetails, {
      key: task.task_id, client, run, task, agents: [], hasHold: false, taskActions,
    }));
  }
  const root = createRoot(document.getElementById('root'));
  t.after(async () => { await act(() => root.unmount()); });
  await act(() => root.render(React.createElement(Jobs)));
  const details = (id) => document.querySelector(`[data-task-details="${id}"]`);
  for (const id of ['A', 'B']) await act(() => details(id).querySelector('.dagJobs__actions button').click());
  assert.deepEqual(calls.map(({ command }) => [command.task_id, command.action]), [['A', 'cancel'], ['B', 'retry']]);
  return {
    cancel: () => act(async () => calls[0].resolve({ disposition: 'cancel_requested' })),
    fail: () => act(async () => calls[0].reject(new Error('Cancel failed'))),
    retry: () => act(async () => calls[1].resolve({ disposition: 'retry_queued' })),
    text: (role) => details('B').querySelector(`p[role="${role}"]`)?.textContent,
  };
}

// B has no receipt while its retry is unanswered.
test('A succeeds while B waits', async (t) => {
  const { cancel, retry, text } = await issueBoth(t);
  await cancel();
  assert.equal(text('status'), undefined);
  await retry();
  assert.equal(text('status'), 'Retry queued');
});

// A failed cancellation must not look like a failed retry.
test('A fails while B waits', async (t) => {
  const { fail, retry, text } = await issueBoth(t);
  await fail();
  assert.equal(text('alert'), undefined);
  await retry();
  assert.equal(text('status'), 'Retry queued');
});

// B keeps its retry receipt when an earlier cancellation finishes last.
test('B succeeds before A', async (t) => {
  const { cancel, retry, text } = await issueBoth(t);
  await retry();
  assert.equal(text('status'), 'Retry queued');
  await cancel();
  assert.equal(text('status'), 'Retry queued');
  assert.doesNotMatch(text('status'), /Stopping/);
});
