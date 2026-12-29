import type { ReactElement } from 'react';
import type { AccountAllowance } from '../bridge/generated/usage.gen';
import { allowanceSummary } from '../shell/AllowancePill';

/*
 * The newest subscription allowance each subscription account reported (5-hour
 * and weekly windows, paid extra usage). Display only. An account that has
 * never reported an allowance has no row rather than showing 0%.
 */
export function AccountAllowances({ accounts }: { readonly accounts: readonly AccountAllowance[] }): ReactElement | null {
  // An account with no reported allowance has no row: there is nothing to show for it.
  const rows = accounts.filter((row) => row.unavailable_attempt_id || (row.allowance && allowanceSummary(row.allowance)));
  if (rows.length === 0) return null;
  return <section className="usageDashboard__section" aria-labelledby="usage-allowance"><h3 id="usage-allowance">Subscription allowance</h3>
    <dl className="usageDashboard__bucketFields">
      {rows.map((row) => <div key={row.account_id}>
        <dt>{row.account_label || row.account_id}</dt>
        <dd>{row.unavailable_attempt_id ? "Allowance unavailable: the usage record could not be read." : row.allowance ? allowanceSummary(row.allowance) : null}</dd>
      </div>)}
    </dl>
  </section>;
}
