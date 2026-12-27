import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { build } from 'vite';

const built = await build({ configFile: false, logLevel: 'silent', build: { write: false, minify: false,
  lib: { entry: fileURLToPath(new URL('../src/bridge/stateTopic.ts', import.meta.url)), formats: ['es'], fileName: 's' } } });
const chunk = (Array.isArray(built) ? built : [built]).flatMap((o) => o.output).find((item) => item.type === 'chunk' && item.isEntry);
const { createPushedReadController, ReadInvalidated } = await import('data:text/javascript;base64,' + Buffer.from(chunk.code).toString('base64'));

function fixture() {
  const listeners = new Set(); const sequences = new Map();
  const client = { subscribeEvents: (fn) => { listeners.add(fn); return () => listeners.delete(fn); }, uiEvent: () => Promise.resolve({}) };
  const push = (topic, scope = '') => { const next = (sequences.get(topic + scope) ?? 0) + 1; sequences.set(topic + scope, next);
    listeners.forEach((fn) => fn({ schema_version: 'gormlin.state.changed.v1', correlation_id: 'c', payload: { topic, scope, revision: 0, sequence: next } })); };
  return { client, push };
}

function retryFixture(t) {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 100_000 });
  const { client, push } = fixture();
  const events = [], reads = [];
  client.uiEvent = async event => { events.push(event); return {}; };
  const controller = createPushedReadController(client, 'ask_user.pending', () => {
    const read = Promise.withResolvers();
    reads.push(read);
    return read.promise;
  });
  t.after(() => controller.dispose());
  return { controller, events, reads, push: () => push('ask_user.pending'), tick: ms => t.mock.timers.tick(ms) };
}

// A lone pending question must reappear without a second host push.
test('a failed read retries without a push and reports recovery once', async t => {
  const { reads, events, tick, push } = retryFixture(t);
  reads[0].reject(new Error('opaque'));
  await reads[0].promise.catch(() => {});
  assert.deepEqual(events, [{ level: 'warn', event: 'state.read.failed', surface: 'shell',
    fields: { topics: 'ask_user.pending', attempt: 1, next_delay_ms: 1000 } }]);
  tick(1000);
  assert.equal(reads.length, 2);
  reads[1].resolve();
  await reads[1].promise;
  assert.equal(events.length, 2);
  assert.deepEqual(events[1], { level: 'info', event: 'state.read.recovered', surface: 'shell',
    fields: { topics: 'ask_user.pending' } });
  tick(60_000);
  assert.equal(reads.length, 2);
  push();
  push();
  reads[2].reject(new Error('opaque'));
  await reads[2].promise.catch(() => {});
  assert.equal(reads.length, 4);
  assert.deepEqual(events[2], events[0]);
  reads[3].resolve();
  await reads[3].promise;
  assert.deepEqual(events.slice(2), events.slice(0, 2));
  tick(60_000);
  assert.equal(reads.length, 4, 'a successful trailing push cancels the retry');
});

// Persistent failure must not flood the host or leave the view stale indefinitely.
test('read retries double to a thirty-second cap', async t => {
  const { reads, events, tick } = retryFixture(t);
  for (const [index, delay] of [1000, 2000, 4000, 8000, 16000, 30000, 30000].entries()) {
    reads[index].reject(new Error('opaque'));
    await reads[index].promise.catch(() => {});
    tick(delay - 1);
    assert.equal(reads.length, index + 1);
    tick(1);
    assert.equal(reads.length, index + 2);
    assert.equal(events.length, index + 1);
    assert.equal(events[index].fields.attempt, index + 1);
    assert.equal(events[index].fields.next_delay_ms, delay);
  }
  reads.at(-1).resolve();
  await reads.at(-1).promise;
});

// Superseded and closed views must not issue stale retries or spurious warnings.
test('only ordinary failures retry and disposal cancels pending work', async t => {
  const { controller, reads, events, tick, push } = retryFixture(t);
  reads[0].reject(new ReadInvalidated());
  await reads[0].promise.catch(() => {});
  const manual = controller.refresh();
  const error = new Error('opaque');
  reads[1].reject(error);
  await assert.rejects(manual, e => e === error);
  tick(60_000);
  assert.equal(reads.length, 2);
  assert.deepEqual(events, []);
  push();
  reads[2].reject(error);
  await reads[2].promise.catch(() => {});
  assert.equal(events.length, 1);
  controller.dispose();
  tick(60_000);
  assert.equal(reads.length, 3);
});
