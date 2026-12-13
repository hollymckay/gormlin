import assert from 'node:assert/strict';
import test from 'node:test';
import { amountText, durationText, estimateCostText, estimateTimeText, liveRemainingSeconds } from './indexEstimateText.ts';

const base = { database: 'vgc', archive: 'active', mode: 'all', model: 'accounts/fireworks/models/qwen3-embedding-8b', hosted: true, records: 336621,
  input_bytes: 356000000, bytes_per_token: 2.94, estimated_tokens: 121088436, cost: '12.1088436', currency: 'USD', estimated_seconds: 5400, time_basis: 'request_rate', time_samples: 20 };

test('durations use the two largest units and round up', () => {
  assert.equal(durationText(44.2), '45 s');
  assert.equal(durationText(61), '2 min');
  assert.equal(durationText(5400), '1 h 30 min');
  assert.equal(durationText(7199), '2 h 00 min');
});

test('amounts are never rounded to zero', () => {
  assert.equal(amountText('0.000010794', 'USD'), '$0.000011');
  assert.equal(amountText('0', 'USD'), '$0.00');
  assert.equal(amountText('0.0123', 'USD'), '$0.0123');
  assert.equal(amountText('12.1088436', 'USD'), '$12.11');
});

test('cost text names local, unpriced and priced estimates', () => {
  assert.match(estimateCostText(base), /About \$12\.11 for about 121,088,436 tokens/);
  assert.match(estimateCostText({ ...base, hosted: false, cost: null, cost_cause: 'local' }), /No charge/);
  assert.match(estimateCostText({ ...base, cost: null, cost_cause: 'pricing_rate_missing:input' }), /No price.*pricing_rate_missing:input/);
});

test('time text states its basis', () => {
  assert.match(estimateTimeText(base), /1 h 30 min of embedding requests.*20 recent requests\. Saving time is not included/);
  assert.match(estimateTimeText({ ...base, time_basis: 'prior_run', time_samples: 18472 }), /last completed run.*18,472 records/);
  assert.match(estimateTimeText({ ...base, time_basis: 'none', estimated_seconds: 0 }), /No measured rate yet/);
  assert.equal(estimateTimeText({ ...base, records: 0 }), 'Nothing to embed.');
});

test('live remaining time comes from the run\'s own settled rate', () => {
  const created = '2026-12-13T06:00:00Z';
  const now = Date.parse(created) + 100_000;
  assert.equal(liveRemainingSeconds({ created_at: created, succeeded: 90, failed: 5, stale: 5, pending: 300 }, now), 300);
  assert.equal(liveRemainingSeconds({ created_at: created, succeeded: 0, failed: 0, stale: 0, pending: 300 }, now), null);
});
