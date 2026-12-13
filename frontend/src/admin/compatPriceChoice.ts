import type { CompatPriceSource } from '../bridge/generated/providers.gen';

/*
 * The price choices for an OpenAI-compatible host, used by the add form and by
 * an account's Set price alike. The only reason a model has no price is that it
 * runs on this computer: a host anywhere else is offered its own price list,
 * where Gormlin reads one, or a price the person types, where 0 says it is
 * free. No price is offered, and is the starting choice, only for a host on
 * this computer. A host whose published price page Gormlin tracks (Fireworks) is offered that page
 * first. The host applies the same rule when it saves.
 */

/** What decides the choices: where the host is, and whether Gormlin reads its price list or its published page. */
export interface CompatPricePlace {
  readonly onThisComputer: boolean;
  readonly readsPriceList: boolean;
  readonly publishedPrices: boolean;
}

export interface CompatPriceValues {
  readonly priceSource: CompatPriceSource;
  readonly inputPrice: string;
  readonly outputPrice: string;
}

export const PRICE_CHOICE_LABELS: Readonly<Record<CompatPriceSource, string>> = {
  listing: 'Use the price the host publishes',
  operator: 'I type a price per million input and output tokens',
  unpriced: 'No price: runs on this computer',
  published: 'Use the host\'s published pricing page (shown under Published model pricing)',
};

/** Said when No price is taken away, and the sentence the host refuses such a save with. */
export const PRICE_REQUIRED_SENTENCE = 'A host that is not on this computer needs a price. Enter one, or 0 if it is free.';

/** The place of a saved account, as the host states it on the account's route. */
export const accountPricePlace = (view: { readonly on_this_computer: boolean; readonly reads_price_list: boolean; readonly published_prices: boolean }): CompatPricePlace =>
  ({ onThisComputer: view.on_this_computer, readsPriceList: view.reads_price_list, publishedPrices: view.published_prices });

/** The choices offered, in the order shown. */
export function offeredPriceSources(place: CompatPricePlace): readonly CompatPriceSource[] {
  const offered: CompatPriceSource[] = place.publishedPrices ? ['published', 'operator']
    : place.readsPriceList ? ['listing', 'operator'] : ['operator'];
  return place.onThisComputer ? [...offered, 'unpriced'] : offered;
}

/** The starting choice: the host's published page or price list where Gormlin reads one, No price on this computer, otherwise a typed price. */
export function defaultPriceSource(place: CompatPricePlace): CompatPriceSource {
  return place.publishedPrices ? 'published' : place.readsPriceList ? 'listing' : place.onThisComputer ? 'unpriced' : 'operator';
}

/** True for a saved account that breaks the rule: a host not on this computer whose price source gives no price. */
export function priceMissing(source: CompatPriceSource, place: CompatPricePlace): boolean {
  return !place.onThisComputer && !offeredPriceSources(place).includes(source);
}

/** A price the host and the form both accept: plain decimal dollars per million tokens, 0 or more. */
const priceText = (value: string): boolean => value.length <= 24 && /^\d{1,12}(?:\.\d{1,12})?$/.test(value);

/** The one reason the price cannot be saved yet, as a plain sentence; undefined when it can. */
export function priceProblem(values: CompatPriceValues, place: CompatPricePlace): string | undefined {
  if (!offeredPriceSources(place).includes(values.priceSource)) return PRICE_REQUIRED_SENTENCE;
  if (values.priceSource !== 'operator') return undefined;
  const input = values.inputPrice.trim(), output = values.outputPrice.trim();
  if (input === '' && output === '') return 'Enter the input and output prices, or 0 for a host that is free.';
  if (!priceText(input)) return 'Enter the input price as dollars per million tokens: a number of 0 or more, such as 0.25.';
  if (!priceText(output)) return 'Enter the output price as dollars per million tokens: a number of 0 or more, such as 1.00.';
  return undefined;
}

/**
 * The price after the host's place changed (the URL or the host kind). A choice the person made stays
 * while it is offered; one they did not make follows the starting choice. When No price stops being
 * offered the price becomes a typed one with empty fields, and the note says why.
 */
export function followPlace(values: CompatPriceValues, place: CompatPricePlace, chosen: boolean): { readonly values: CompatPriceValues; readonly note?: string } {
  const offered = offeredPriceSources(place);
  const start = defaultPriceSource(place);
  if (offered.includes(values.priceSource) && (chosen || values.priceSource === start)) return { values };
  const next: CompatPriceSource = chosen && !place.onThisComputer ? 'operator' : start;
  const note = values.priceSource === 'unpriced' && !place.onThisComputer ? PRICE_REQUIRED_SENTENCE : undefined;
  return { values: { priceSource: next, inputPrice: '', outputPrice: '' }, ...(note ? { note } : {}) };
}
