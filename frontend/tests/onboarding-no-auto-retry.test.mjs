import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { build } from 'vite';

async function load(path, name) {
  const built = await build({ configFile: false, logLevel: 'silent', build: { write: false, minify: false,
    lib: { entry: fileURLToPath(new URL(path, import.meta.url)), formats: ['es'], fileName: name } } });
  const chunk = (Array.isArray(built) ? built : [built]).flatMap((o) => o.output).find((item) => item.type === 'chunk' && item.isEntry);
  return import('data:text/javascript;base64,' + Buffer.from(chunk.code).toString('base64'));
}
const { OnboardingStateOwner } = await load('../src/onboarding/onboardingState.ts', 'onboarding');
const { PageAccessibilityOwner } = await load('../src/onboarding/pageAccessibilityState.ts', 'accessibility');
const { ModelDefaultOwner } = await load('../src/onboarding/modelDefaultState.ts', 'modeldefault');
const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const refusal = { code: 'ERR-ROUTE-UNAVAILABLE' };
const BOUND = { timeout: 5000 };

// Every owner is stopped in `finally`, so a failing assertion ends the test in bounded time instead of leaving timers alive.
async function withOwner(owner, body) { try { await body(); } finally { owner.stop(); } }

test('a failed setup-preference read is one attempt, shown with its cause, and read again only on the operator Retry', BOUND, async () => {
  let reads = 0; const events = [];
  const owner = new OnboardingStateOwner({ client: { readConfig: async () => { reads += 1; throw refusal; }, applyConfig: async () => { throw refusal; } }, report: (event) => events.push(event) });
  await withOwner(owner, async () => {
    let state; owner.start((next) => { state = next; }); owner.setReady(true);
    await wait(700);
    assert.equal(reads, 1, 'nothing reads again on its own');
    assert.match(state.error, /could not be read/); assert.doesNotMatch(state.error, /[Rr]etrying automatically/);
    owner.retry(); await wait(50);
    assert.equal(reads, 2, 'the operator Retry reads once more');
    assert.equal(events.filter((event) => event.event === 'onboarding.read_failed').length, 2);
  });
});

test('a failed accessibility read is one attempt until the operator Retry', BOUND, async () => {
  let reads = 0;
  const owner = new PageAccessibilityOwner({ readConfig: async () => { reads += 1; throw refusal; }, applyConfig: async () => { throw refusal; } }, () => undefined);
  await withOwner(owner, async () => {
    let state; owner.start((next) => { state = next; }); owner.setReady(true);
    await wait(700);
    assert.equal(reads, 1); assert.doesNotMatch(state.error, /[Rr]etrying automatically/);
    owner.read(); await wait(50); assert.equal(reads, 2);
  });
});

test('a failed starting-model read is one attempt, with no attempt counter, until the operator Retry', BOUND, async () => {
  let reads = 0;
  const owner = new ModelDefaultOwner({ conversationModelDefaultRead: async () => { reads += 1; throw refusal; }, conversationModelDefaultSet: async () => { throw refusal; } }, () => undefined);
  await withOwner(owner, async () => {
    let state; owner.start((next) => { state = next; }); owner.setReady(true);
    await wait(700);
    assert.equal(reads, 1); assert.doesNotMatch(state.error, /automatic|attempt/i);
    owner.read(); await wait(50); assert.equal(reads, 2);
  });
});

const preferences = [
  { field: 'onboarding', first: 'completed', next: 'skipped', choose: 'finish', retry: 'retry', follow: 'configChanged',
    owner: (client, mint) => new OnboardingStateOwner({ client, mint, report: () => undefined }) },
  { field: 'page_accessibility_policy', first: 'auto', next: 'none', choose: 'choose', retry: 'read', follow: 'follow',
    owner: (client, mint) => new PageAccessibilityOwner(client, () => undefined, mint) },
];

for (const { field, first, next, choose, retry, follow, owner: makeOwner } of preferences) {
  test(`${field} retries an unconfirmed field-only save with the same command before sending the queued choice`, BOUND, async () => {
    const calls = [];
    let reads = 0;
    let ids = 0;
    const owner = makeOwner({
      readConfig: async () => ({ revision: ++reads, accounts: [{ account_id: 'acct-synthetic' }], general: { [field]: '' } }),
      applyConfig: async (command) => {
        calls.push(command);
        if (calls.length === 1) throw { code: 'reply-timeout' };
        return { outcome: 'applied', resulting_revision: reads + calls.length };
      },
    }, () => `command-${++ids}`);
    const expected = (id, choice) => ({ command_id: id, patch: { general: { [field]: choice } } });
    await withOwner(owner, async () => {
      let state;
      owner.start((nextState) => { state = nextState; });
      owner.setReady(true);
      await wait(0);
      owner[choose](first);
      await wait(0);
      assert.deepEqual(calls, [expected('command-1', first)]);
      assert.match(state.error, /could not be saved/);

      owner[follow]();
      owner[choose](next);
      await wait(0);
      assert.equal(reads, 1);
      assert.equal(calls.length, 1, 'a push and a later choice leave the uncertain save for explicit Retry');

      owner[retry]();
      await wait(0);
      assert.equal(reads, 1, 'the outstanding save does not depend on a fresh config read');
      assert.deepEqual(calls, [expected('command-1', first), expected('command-1', first), expected('command-2', next)]);
      assert.equal(state.preference, next);
      assert.equal(state.error, '');
      assert.equal(state.persisting, false);
      owner[retry]();
      await wait(0);
      assert.equal(reads, 2, 'Retry with no outstanding save refreshes the preference');
    });
  });
}

test('an explicit save rejection is shown and only Retry sends a new command', BOUND, async () => {
  const calls = [];
  let ids = 0;
  const owner = new OnboardingStateOwner({ client: {
    readConfig: async () => ({ revision: 1, accounts: [{ account_id: 'acct-synthetic' }], general: { onboarding: '' } }),
    applyConfig: async (command) => {
      calls.push(command);
      return calls.length === 1 ? { outcome: 'rejected', error_code: 'ERR-CONFIG-INVALID', resulting_revision: null }
        : { outcome: 'applied', resulting_revision: 2 };
    },
  }, report: () => undefined, mint: () => `command-${++ids}` });
  await withOwner(owner, async () => {
    let state;
    owner.start((next) => { state = next; });
    owner.setReady(true);
    await wait(0);
    owner.finish('skipped');
    await wait(0);
    assert.equal(calls.length, 1);
    assert.match(state.error, /could not be saved/);
    owner.retry();
    await wait(0);
    assert.deepEqual(calls.map((command) => command.command_id), ['command-1', 'command-2']);
    assert.equal(state.error, '');
  });
});

// The project lead, 2026-11-05 20:48: a profile from before the plain-file homes has accounts but lost its marker with the ledger.
// Its accounts mean setup is done; only a profile with no account and no marker gets first run.
test('first run shows only when there is no marker and no provider account', BOUND, async () => {
  for (const [accounts, expected] of [[[{ account_id: 'acct-synthetic' }], 'workspace'], [[], 'setup']]) {
    const events = [];
    const owner = new OnboardingStateOwner({ client: { readConfig: async () => ({ revision: 3, accounts, general: { onboarding: '' } }),
      applyConfig: async () => { throw refusal; } }, report: (event) => events.push(event) });
    await withOwner(owner, async () => {
      let state; owner.start((next) => { state = next; }); owner.setReady(true);
      await wait(50);
      assert.equal(state.phase, expected, `${accounts.length} accounts, no marker`);
      assert.equal(events.some((event) => event.event === 'onboarding.marker_absent_accounts_present'), accounts.length > 0);
    });
  }
});

// A fresh install: connecting the first account must not close the setup that is adding it.
test('an open first run stays through its own new account and ends only on finish, skip or another window', BOUND, async () => {
  for (const end of ['finish', 'elsewhere']) {
    const view = { revision: 1, accounts: [], general: { onboarding: '' } };
    const owner = new OnboardingStateOwner({ client: { readConfig: async () => structuredClone(view),
      applyConfig: async () => ({ outcome: 'applied', resulting_revision: 9 }) }, report: () => undefined });
    await withOwner(owner, async () => {
      let state; owner.start((next) => { state = next; }); owner.setReady(true); await wait(0);
      assert.equal(state.phase, 'setup');
      view.accounts = [{ account_id: 'acct-synthetic' }]; owner.configChanged(); await wait(0);
      assert.equal(state.phase, 'setup', 'the account made on page 1 does not end setup');
      if (end === 'finish') owner.finish('completed'); else { view.general.onboarding = 'completed'; owner.configChanged(); }
      await wait(0);
      assert.equal(state.phase, 'workspace', end);
    });
  }
});

// Closing the app after the first account must not end setup: the open first run is saved before an account can be added.
test('an open first run is saved as in progress, goes on after a restart, and an answer replaces a failed mark', BOUND, async () => {
  const run = async (view, refusals, body) => {
    const calls = [];
    const owner = new OnboardingStateOwner({ client: { readConfig: async () => structuredClone(view),
      applyConfig: async ({ patch }) => { calls.push(patch.general.onboarding); if (calls.length <= refusals) throw refusal;
        return { outcome: 'applied', resulting_revision: view.revision + calls.length }; } }, report: () => undefined });
    await withOwner(owner, async () => {
      let state; owner.start((next) => { state = next; }); owner.setReady(true); await wait(0);
      await body(owner, () => state, calls);
    });
  };
  const fresh = { revision: 1, accounts: [], general: { onboarding: '' } };
  await run(fresh, 0, async (_owner, state, calls) => { assert.deepEqual(calls, ['in_progress']); assert.equal(state().unmarked, false); });
  await run({ ...fresh, accounts: [{ account_id: 'acct-synthetic' }], general: { onboarding: 'in_progress' } }, 0, async (_owner, state, calls) => {
    assert.equal(state().phase, 'setup'); assert.deepEqual(calls, []);
  });
  await run(fresh, 1, async (owner, state, calls) => {
    assert.equal(state().unmarked, true); assert.match(state().error, /could not be saved/);
    owner.finish('skipped'); await wait(0);
    assert.deepEqual(calls, ['in_progress', 'in_progress', 'skipped']);
    assert.equal(state().phase, 'workspace'); assert.equal(state().preference, 'skipped');
  });
});
