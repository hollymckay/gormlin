import type { LastingRequests } from './acrossDrops';
import { ProviderAccountSignInSchema, ProviderAccountUpdateSchema, ProviderProbeOutcomeSchema } from './generated/providers.gen';
import type {
  CompatPriceSource, ProviderProbeOutcomeReply, ProviderAccountAction, ProviderAccountSignIn, ProviderAccountSignInReply, ProviderAccountUpdate, ProviderAccountUpdateReply,
} from './generated/providers.gen';
import type { ClientRequest } from './clientRequests';
import { publishProviderModelInvalidation } from './providerModelInvalidationEvents';

export interface ProviderAccountClient {
  readonly readProviderProbeOutcome: (commandID: string, accountID: string) => Promise<ProviderProbeOutcomeReply>;
  /** One account Save. `secret` is only sent for replace_key; `model` for probe, or the price-table row a set_price edits ("*" = every other model); the price only for set_price. */
  readonly updateProviderAccount: (input: { accountID: string; action: ProviderAccountAction; secret?: string; model?: string; commandID?: string;
    price?: { source: CompatPriceSource; input?: string; output?: string } }) => Promise<ProviderAccountUpdateReply>;
  /** Opens the vendor's own sign-in for this account where it reads its login. cancelProviderRouteEnrollment(commandID) ends one that waits. */
  readonly launchProviderAccountSignIn: (accountID: string, commandID: string) => Promise<ProviderAccountSignInReply>;
}

const invalidationCause = (action: ProviderAccountAction) =>
  action === 'remove' ? 'account_removed' as const
    : action === 'enable' ? 'account_enabled' as const
      : action === 'disable' ? 'account_disabled' as const
        : action === 'probe' ? 'compat_dialect_probed' as const : undefined;

// Replies are typed by the generated wire layer, not re-validated. The new key
// travels once in the replace_key command and is never kept or echoed here.
// An account change goes on over a dropped connection; a sign-in does too, through its caller, who may end the wait.
export function providerAccountRequests(request: ClientRequest, { setting, once }: LastingRequests): ProviderAccountClient {
  return {
    async readProviderProbeOutcome(commandID, accountID) {
      return (await request('query', ProviderProbeOutcomeSchema, { command_id: commandID, account_id: accountID }, [ProviderProbeOutcomeSchema], 10_000)) as ProviderProbeOutcomeReply;
    },
    async updateProviderAccount(input) {
      const payload: ProviderAccountUpdate = {
        command_id: input.action === 'probe' ? input.commandID ?? crypto.randomUUID() : crypto.randomUUID(), account_id: input.accountID, action: input.action,
        ...(input.action === 'replace_key' ? { secret: input.secret ?? '' } : {}),
        ...(input.action === 'probe' || (input.action === 'set_price' && input.model) ? { model: input.model ?? '' } : {}),
        ...(input.action === 'set_price' && input.price ? { price_source: input.price.source,
          ...(input.price.source === 'operator' ? { operator_input_per_million: input.price.input ?? '', operator_output_per_million: input.price.output ?? '' } : {}) } : {}),
      };
      const reply = (await (input.action === 'probe' || input.action === 'remove' ? once : setting)('command', ProviderAccountUpdateSchema, { ...payload }, [ProviderAccountUpdateSchema], 130_000)) as ProviderAccountUpdateReply;
      const cause = invalidationCause(input.action);
      if (cause && (input.action !== 'probe' || reply.probe?.save_state === 'saved')) publishProviderModelInvalidation({ cause, accountId: reply.account_id, configurationRevision: reply.resulting_revision });
      return reply;
    },
    async launchProviderAccountSignIn(accountID, commandID) {
      const payload: ProviderAccountSignIn = { command_id: commandID, account_id: accountID };
      // No clock runs while a person signs in; a newer sign-in ends a waiting one.
      return (await request('command', ProviderAccountSignInSchema, { ...payload }, [ProviderAccountSignInSchema], null)) as ProviderAccountSignInReply;
    },
  };
}
