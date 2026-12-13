import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { build } from 'vite';

const built = await build({ configFile: false, logLevel: 'silent', build: { write: false, minify: false,
  lib: { entry: fileURLToPath(new URL('./fixtures/compatPriceChoiceExports.ts', import.meta.url)), formats: ['es'], fileName: 'compat-price-choice' } } });
const chunk = (Array.isArray(built) ? built : [built]).flatMap((o) => o.output).find((i) => i.type === 'chunk' && i.isEntry);
const { compatHostOnThisComputer, offeredPriceSources, defaultPriceSource, priceProblem, priceMissing, PRICE_REQUIRED_SENTENCE, PRICE_CHOICE_LABELS,
  compatFormFromPreset, compatFormPlace, editCompatForm } = await import('data:text/javascript;base64,' + Buffer.from(chunk.code).toString('base64'));

// The host's presets as the bridge sends them. Fireworks carries an old "unpriced" default here: the
// form's starting price must come from where the host is and what Gormlin reads for it, not that field.
const PRESETS = [
  { kind: 'openrouter', label: 'OpenRouter', base_url: 'https://openrouter.ai/api/v1', price_source: 'listing', reads_price_list: true, published_prices: false },
  { kind: 'fireworks', label: 'Fireworks', base_url: 'https://api.fireworks.ai/inference/v1', price_source: 'unpriced', reads_price_list: false, published_prices: true },
  { kind: 'custom', label: 'Custom host', base_url: '', price_source: 'operator', reads_price_list: false, published_prices: false },
];
const SENTENCE = 'A host that is not on this computer needs a price. Enter one, or 0 if it is free.';

test('the form decides "on this computer" exactly as the host does, over the shared table', () => {
  const table = JSON.parse(readFileSync(new URL('../../internal/providerconfig/testdata/compat_on_this_computer.json', import.meta.url), 'utf8'));
  assert.ok(table.cases.length >= 40);
  for (const { url, on_this_computer: expected } of table.cases) assert.equal(compatHostOnThisComputer(url), expected, url);
});

test('offered choices and the starting choice for each kind of host', () => {
  const custom = (url) => editCompatForm(compatFormFromPreset('custom', PRESETS), { baseURL: url }, PRESETS);
  const local = custom('http://localhost:1234/v1');
  assert.deepEqual(offeredPriceSources(compatFormPlace('custom', local.values.baseURL, PRESETS)), ['operator', 'unpriced']);
  assert.equal(local.values.priceSource, 'unpriced');
  const remote = custom('https://llm.example.com/v1');
  assert.deepEqual(offeredPriceSources(compatFormPlace('custom', remote.values.baseURL, PRESETS)), ['operator']);
  assert.equal(remote.values.priceSource, 'operator');
  assert.equal(remote.values.inputPrice, '');
  const openrouter = compatFormFromPreset('openrouter', PRESETS);
  assert.deepEqual(offeredPriceSources(compatFormPlace('openrouter', openrouter.values.baseURL, PRESETS)), ['listing', 'operator']);
  assert.equal(openrouter.values.priceSource, 'listing');
  const fireworks = compatFormFromPreset('fireworks', PRESETS);
  // Fireworks' published page is tracked by pricing: it is offered first and is the starting choice.
  assert.deepEqual(offeredPriceSources(compatFormPlace('fireworks', fireworks.values.baseURL, PRESETS)), ['published', 'operator']);
  assert.deepEqual([fireworks.values.priceSource, fireworks.values.inputPrice, fireworks.values.outputPrice], ['published', '', '']);
  assert.equal(priceProblem(fireworks.values, compatFormPlace('fireworks', fireworks.values.baseURL, PRESETS)), undefined);
  assert.equal(priceMissing('published', { onThisComputer: false, readsPriceList: false, publishedPrices: false }), true);
  assert.equal(defaultPriceSource({ onThisComputer: true, readsPriceList: false, publishedPrices: false }), 'unpriced');
  assert.equal(PRICE_CHOICE_LABELS.unpriced, 'No price: runs on this computer');
  assert.equal(PRICE_REQUIRED_SENTENCE, SENTENCE);
});

test('moving the URL between this computer and elsewhere changes the choice at once and says why', () => {
  let state = compatFormFromPreset('custom', PRESETS);
  state = editCompatForm(state, { baseURL: 'http://127.0.0.1:1234/v1' }, PRESETS);
  assert.equal(state.values.priceSource, 'unpriced');
  assert.equal(state.priceNote, undefined);
  state = editCompatForm(state, { baseURL: 'https://host.example/v1' }, PRESETS);
  assert.deepEqual([state.values.priceSource, state.values.inputPrice, state.values.outputPrice], ['operator', '', '']);
  assert.equal(state.priceNote, SENTENCE);
  state = editCompatForm(state, { displayName: 'Host' }, PRESETS);
  assert.equal(state.priceNote, SENTENCE, 'the reason stays until the price is touched');
  const place = compatFormPlace('custom', state.values.baseURL, PRESETS);
  assert.equal(priceProblem(state.values, place), 'Enter the input and output prices, or 0 for a host that is free.');
  state = editCompatForm(state, { inputPrice: '0' }, PRESETS);
  assert.equal(state.priceNote, undefined);
  assert.match(priceProblem(state.values, place), /output price/);
  state = editCompatForm(state, { outputPrice: '0' }, PRESETS);
  assert.equal(priceProblem(state.values, place), undefined, 'a typed 0 is a price');
  // A chosen typed price stays when the host moves to this computer; a chosen No price does not survive moving off it.
  state = editCompatForm(state, { baseURL: 'http://localhost:8080/v1' }, PRESETS);
  assert.deepEqual([state.values.priceSource, state.values.inputPrice], ['operator', '0']);
  state = editCompatForm(state, { priceSource: 'unpriced' }, PRESETS);
  state = editCompatForm(state, { baseURL: 'http://192.168.1.20:8080/v1' }, PRESETS);
  assert.deepEqual([state.values.priceSource, state.values.inputPrice, state.priceNote], ['operator', '', SENTENCE]);
});

test('prices are plain numbers of 0 or more; a saved host off this computer without one is missing its price', () => {
  const place = { onThisComputer: false, readsPriceList: false, publishedPrices: false };
  const typed = (inputPrice, outputPrice) => priceProblem({ priceSource: 'operator', inputPrice, outputPrice }, place);
  for (const [input, output] of [['0', '0'], ['0.25', '1'], ['12.5', '0.000001']]) assert.equal(typed(input, output), undefined, `${input}/${output}`);
  for (const [input, output] of [['-1', '0'], ['abc', '0'], ['.5', '0'], ['0', '1e3'], ['0', '']]) assert.notEqual(typed(input, output), undefined, `${input}/${output}`);
  assert.equal(priceProblem({ priceSource: 'unpriced', inputPrice: '', outputPrice: '' }, place), SENTENCE);
  assert.equal(priceMissing('unpriced', place), true);
  assert.equal(priceMissing('listing', place), true, 'a listing Gormlin does not read states no price');
  assert.equal(priceMissing('listing', { onThisComputer: false, readsPriceList: true, publishedPrices: false }), false);
  assert.equal(priceMissing('operator', place), false);
  assert.equal(priceMissing('unpriced', { onThisComputer: true, readsPriceList: false, publishedPrices: false }), false);
});
