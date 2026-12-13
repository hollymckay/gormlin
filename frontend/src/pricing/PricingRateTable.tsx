import { useState, type ReactElement } from 'react';
import type { PricingSnapshot } from '../bridge/generated/pricing.gen';

const shown = (value: string | number | undefined): string => value === undefined || value === '' ? 'unavailable' : String(value);
const RATE_PAGE_SIZE = 50;
const clockText = (minute: number): string => `${String(Math.floor(minute / 60)).padStart(2, '0')}:${String(minute % 60).padStart(2, '0')} UTC`;

function ratePeriod(rate: PricingSnapshot['rates'][number]): string {
  if (rate.rate_period !== 'off_peak' || !rate.off_peak_window) return shown(rate.rate_period?.replace(/_/g, '-'));
  const window = rate.off_peak_window;
  return `off-peak · weekdays outside ${clockText(window.weekday_peak_start_minute_utc)}–${clockText(window.weekday_peak_end_minute_utc)}; weekends all day`;
}

function categoryLabel(vendor: string, category: string): string {
  return (vendor === 'ollama' || vendor === 'fireworks') && category === 'cache_read' ? 'Cached input' : category;
}

export function PricingRateTable({ snapshot }: { readonly snapshot: PricingSnapshot }): ReactElement {
  const [visibleCount, setVisibleCount] = useState(RATE_PAGE_SIZE);
  const visibleRates = snapshot.rates.slice(0, visibleCount);

  return (
    <details className="pricing__rates">
      <summary>Inspect {snapshot.rates.length} published rate rows</summary>
      <p className="pricing__rateCount" aria-live="polite">
        Showing {visibleRates.length} of {snapshot.rates.length} rows.
      </p>
      <div className="pricing__tableWrap">
        <table>
          <thead>
            <tr>
              <th>Exact model</th>
              <th>Tier</th>
              <th>Rate period</th>
              <th>Context band</th>
              <th>Category</th>
              <th>Published rate</th>
              <th>Source locator</th>
            </tr>
          </thead>
          <tbody>
            {visibleRates.map((rate, index) => (
              <tr key={`${rate.vendor_model_id}:${rate.service_tier}:${rate.context_band}:${rate.category}:${index}`}>
                <td>
                  <strong>{rate.model_display_name}</strong>
                  <br />
                  <code>{shown(rate.vendor_model_id)}</code>
                  {!rate.available && <span className="pricing__unpriced"> · unavailable</span>}
                </td>
                <td>{shown(rate.service_tier)}</td>
                <td>{ratePeriod(rate)}</td>
                <td>
                  {shown(rate.context_band)}
                  {rate.context_min_inclusive !== undefined || rate.context_max_exclusive !== undefined
                    ? ` (${shown(rate.context_min_inclusive)}–${shown(rate.context_max_exclusive)})`
                    : ''}
                </td>
                <td>{categoryLabel(rate.vendor_id, rate.category)}</td>
                <td>
                  {rate.price_per_million_tokens === undefined
                    ? 'unpriced'
                    : `${rate.price_per_million_tokens} ${rate.currency} / 1M tokens`}
                </td>
                <td><code>{rate.source_locator}</code></td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {visibleCount < snapshot.rates.length && (
        <button
          type="button"
          className="pricing__showMoreRates"
          onClick={() => setVisibleCount((count) => Math.min(count + RATE_PAGE_SIZE, snapshot.rates.length))}
        >
          Show next {Math.min(RATE_PAGE_SIZE, snapshot.rates.length - visibleCount)} rate rows
        </button>
      )}
    </details>
  );
}
