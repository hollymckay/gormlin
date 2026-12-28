import { claudeSessionOwnership } from './claudeSessionWords';
/**
 * Pure projection of one account's credential source for Admin: where its
 * credential comes from (never the credential), which key it can take, and
 * the words for an account-update receipt. Renders nothing.
 */
import type { ProviderTopologyCredential, ProviderTopology } from '../bridge/generated/providers.gen';
import type { ProviderAccountUpdateReply } from '../bridge/generated/providers.gen';
import type { ProviderKeyGuidanceId } from '../providers/providerKeyGuidance';
import type { ProviderAccountRow } from './providerAccounts';

const CODEX_ROUTES = new Set(['RT-OPENAI-SUBSCRIPTION-APPSERVER', 'openai.subscription.app-server']);
const SIWC_ROUTES = new Set(['RT-OPENAI-SUBSCRIPTION-RESPONSES', 'openai.subscription.responses']);

/** The key guidance a keyed route takes, or undefined for a route with no key (Codex, local Ollama). */
const KEYED_ROUTES: Readonly<Record<string, ProviderKeyGuidanceId>> = {
  'RT-OPENAI-API-HTTP': 'openai', 'openai.api.http': 'openai',
  'RT-ANTHROPIC-API-MESSAGES': 'anthropic', 'anthropic.api.messages': 'anthropic',
  'RT-GEMINI-API-GENERATE-CONTENT': 'gemini', 'gemini.api.generate-content': 'gemini',
  'RT-OLLAMA-SUBSCRIPTION-CLOUD-HTTP': 'ollama', 'ollama.subscription.cloud-http': 'ollama',
  'RT-ANTHROPIC-SUBSCRIPTION-MESSAGES': 'anthropic-subscription-token', 'anthropic.subscription.messages': 'anthropic-subscription-token',
};

export interface AccountSource {
  readonly credential?: ProviderTopologyCredential;
  /** One short phrase for the account summary line. */
  readonly summary?: string;
  /** The full, exact description for the Details disclosure. */
  readonly detail?: string;
  readonly keyGuidance?: ProviderKeyGuidanceId;
  readonly codex: boolean;
  readonly siwc: boolean;
  /** A payer problem with this account's sign-in, in one sentence (from the host). */
  readonly notice?: string;
}

export function accountSource(view: ProviderTopology | null, row: ProviderAccountRow): AccountSource {
  const route = row.routes.length === 1 ? row.routes[0].route : undefined;
  const credential = route && view ? view.credentials.find((item) => item.credential_reference_id === route.credential_reference_id) : undefined;
  const codex = route !== undefined && CODEX_ROUTES.has(route.route_type_id);
  const siwc = route !== undefined && SIWC_ROUTES.has(route.route_type_id);
  // A Claude subscription takes a replacement only for a token already pasted:
  // its sign-in is never converted to a pasted setup token (the project lead's veto).
  const keyed = route ? KEYED_ROUTES[route.route_type_id] : undefined;
  const keyGuidance = keyed === 'anthropic-subscription-token' && credential?.source_class !== 'pasted_key' ? undefined : keyed;
  const base = { credential, keyGuidance, codex, siwc, ...(credential?.sign_in_notice ? { notice: credential.sign_in_notice } : {}) };
  if (siwc) return { ...base, summary: credential?.sign_in_email ? `ChatGPT sign-in · ${credential.sign_in_email}` : 'ChatGPT sign-in', detail: 'Gormlin keeps this account’s ChatGPT authorization in its protected credential store. To sign in again, also after your ChatGPT email changed, use Continue with ChatGPT.' };
  switch (credential?.source_class) {
    case 'environment':
      return { ...base, summary: 'Key from your environment',
        detail: `Reads the environment variable ${credential.environment_name ?? '(name not recorded)'} each time it is used. Change that variable and relaunch Gormlin to rotate it, or use Replace key to paste a different one.` };
    case 'pasted_key':
      return { ...base, summary: 'Pasted key', detail: 'Uses the key you pasted, which Gormlin keeps in its protected store and never shows.' };
    case 'sign_in_file':
      return codex
        ? { ...base, summary: codexSummary(credential), detail: `Uses the ChatGPT login Codex keeps in ${credential.sign_in_location ?? '(location not recorded)'}. ${codexLoginLine(credential)}Sign in replaces it.` }
        : { ...base, summary: 'Claude sign-in', detail: `Observes the Claude Code sign-in in ${credential.sign_in_location ?? '(location not recorded)'}. ${claudeSessionOwnership}` };
    case 'local_endpoint':
      return { ...base, detail: 'Uses a local server; no credential.' };
    default:
      return base;
  }
}

function codexSummary(credential: ProviderTopologyCredential): string {
  switch (credential.sign_in_state) {
    case 'not_signed_in': return 'Codex sign-in · not signed in yet';
    case 'not_chatgpt': return 'Codex sign-in · not a ChatGPT login';
    case 'unreadable': return 'Codex sign-in · unreadable';
    default: return credential.sign_in_login ? `Codex sign-in · login ${credential.sign_in_login}` : 'Codex sign-in';
  }
}

/** Which ChatGPT login (by fingerprint, never its identity) the sign-in held, and any change. */
function codexLoginLine(credential: ProviderTopologyCredential): string {
  if (!credential.sign_in_login) return '';
  const since = credential.sign_in_login_since ? ` since ${new Date(credential.sign_in_login_since).toLocaleString()}` : '';
  const before = credential.sign_in_previous_login ? ` (it held login ${credential.sign_in_previous_login} before)` : '';
  return `Last seen holding ChatGPT login ${credential.sign_in_login}${since}${before}; the label is a fingerprint, not the account. `;
}

/** Words for an account-update receipt: what happened and anything the operator must now do. */
export function accountReceiptLines(reply: ProviderAccountUpdateReply): readonly string[] {
  const lines: string[] = [];
  switch (reply.action) {
    case 'disable': lines.push('Account disabled. Nothing will bill it until you enable it again.'); break;
    case 'enable': lines.push(reply.route_notices.length > 0 ? 'Account enabled, but not every route could be switched back on:' : 'Account enabled.'); break;
    case 'remove': lines.push('Account removed. Past turns keep their record of what it billed.'); break;
    case 'replace_key':
      lines.push(reply.key_verified
        ? `Key replaced. The provider listed ${reply.model_count ?? 0} models with it.`
        : `Key replaced, but the provider could not be reached to check it (${reply.key_cause ?? 'not observed'}). The next request will show whether it works.`);
      break;
  }
  for (const notice of reply.notices) {
    switch (notice) {
      case 'conversation_default_cleared': lines.push('This account held the default model, so the default is now cleared. Choose a new model in the chat panel.'); break;
      case 'fallback_steps_removed': lines.push('Fallback steps that used this account\'s models were removed.'); break;
      case 'source_converted_to_pasted_key': lines.push('This account now uses the pasted key instead of the one it read before.'); break;
      case 'stored_key_unlinked': lines.push('This profile no longer references the key. Protected copies are retained because other profiles or backups may still use them.'); break;
      case 'stored_key_erased': lines.push('The key Gormlin stored for this account was erased.'); break;
      case 'stored_key_not_erased': lines.push('The saved key reference could not be removed from this profile; the host log names it. Protected copies may also remain in other profiles or backups.'); break;
      case 'codex_sign_in_erased': lines.push(`The ChatGPT sign-in Gormlin kept for this account was erased${reply.sign_in_location ? ` (${reply.sign_in_location})` : ''}.`); break;
      case 'codex_sign_in_not_erased': lines.push(`The ChatGPT sign-in Gormlin kept for this account could not be erased and is still in ${reply.sign_in_location ?? 'its sign-in folder'}. Delete that folder to remove the login.`); break;
      case 'codex_cli_sign_in_kept': lines.push(`This account used the Codex CLI's own sign-in${reply.sign_in_location ? ` in ${reply.sign_in_location}` : ''}. Codex itself still uses it, so Gormlin left it in place.`); break;
      case 'routes_left_disabled': break;
      default: lines.push(`Host notice: ${notice}.`);
    }
  }
  for (const route of reply.route_notices) {
    lines.push(route.cause === 'route_type_not_registered'
      ? `Route ${route.label} stays disabled: this Gormlin does not know its route type. Remove the account and add it again.`
      : route.cause === 'route_settings_missing'
        ? `Route ${route.label} stays disabled: its settings are missing. Remove the account and add it again.`
        : `Route ${route.label} stays disabled (${route.cause}).`);
  }
  return lines;
}
