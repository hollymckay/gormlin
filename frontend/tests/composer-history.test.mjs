import assert from 'node:assert/strict';
import test from 'node:test';
import { appendHistory, parseHistory, saveHistory, stepHistory, textareaAtEdge, COMPOSER_HISTORY_KEY } from '../src/shell/composer/composerHistory.ts';

test('append skips blanks and an immediate repeat, and keeps only the newest limit', () => {
  assert.deepEqual(appendHistory([], '   ', 3), []);
  assert.deepEqual(appendHistory(['a'], 'a', 3), ['a']);
  assert.deepEqual(appendHistory(['a', 'b'], 'a', 3), ['a', 'b', 'a']);
  assert.deepEqual(appendHistory(['a', 'b', 'c'], 'd', 3), ['b', 'c', 'd']);
  assert.deepEqual(appendHistory(['a', 'b', 'c', 'd'], 'e', 2), ['d', 'e']);
});

test('parse reads only a JSON array of strings', () => {
  assert.deepEqual(parseHistory(null), []);
  assert.deepEqual(parseHistory('not json'), []);
  assert.deepEqual(parseHistory('[1,"a"]'), []);
  assert.deepEqual(parseHistory('{"a":1}'), []);
  assert.deepEqual(parseHistory('["a","b"]'), ['a', 'b']);
});

test('save halves from the oldest end until the store accepts', () => {
  const written = [];
  const storage = { getItem: () => null, setItem: (key, value) => { if (value.length > 12) throw new Error('quota'); written.push([key, value]); } };
  assert.deepEqual(saveHistory(storage, ['a', 'b', 'c', 'd']), ['c', 'd']);
  assert.deepEqual(written, [[COMPOSER_HISTORY_KEY, '["c","d"]']]);
});

test('up and down walk the history and never replace a draft or an edited recall', () => {
  const entries = ['one', 'two', 'three'];
  const load = () => entries;
  assert.equal(stepHistory(null, 'typed', -1, load), null, 'a draft keeps the caret');
  assert.equal(stepHistory(null, '', 1, load), null, 'down does not start browsing');
  assert.equal(stepHistory(null, '', -1, () => []), null, 'empty history');
  let step = stepHistory(null, '', -1, load);
  assert.equal(step.show, 'three');
  step = stepHistory(step.browse, step.show, -1, load);
  assert.equal(step.show, 'two');
  step = stepHistory(step.browse, step.show, -1, load);
  assert.equal(step.show, 'one');
  const top = stepHistory(step.browse, step.show, -1, load);
  assert.equal(top.show, 'one', 'up at the oldest stays');
  assert.equal(stepHistory(step.browse, 'one edited', -1, load), null, 'an edited recall keeps the caret');
  step = stepHistory(step.browse, step.show, 1, load);
  assert.equal(step.show, 'two');
  step = stepHistory(step.browse, step.show, 1, load);
  assert.equal(step.show, 'three');
  step = stepHistory(step.browse, step.show, 1, load);
  assert.deepEqual(step, { browse: null, show: '' }, 'down past the newest empties the box');
});

test('a textarea caret is at the up edge on the first line and the down edge on the last', () => {
  const at = (value, start, end = start) => ({ value, selectionStart: start, selectionEnd: end });
  assert.equal(textareaAtEdge(at('', 0), 'up'), true);
  assert.equal(textareaAtEdge(at('', 0), 'down'), true);
  assert.equal(textareaAtEdge(at('ab\ncd', 2), 'up'), true, 'end of line one');
  assert.equal(textareaAtEdge(at('ab\ncd', 2), 'down'), false);
  assert.equal(textareaAtEdge(at('ab\ncd', 3), 'up'), false, 'start of line two');
  assert.equal(textareaAtEdge(at('ab\ncd', 5), 'down'), true);
  assert.equal(textareaAtEdge(at('ab\ncd', 0, 5), 'up'), false, 'a selection is never an edge');
});
