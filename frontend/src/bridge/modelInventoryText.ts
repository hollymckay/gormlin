import type { SourceModelsCause, SourceModelsReply } from './generated/providers.gen';

/** The host's compact duration ("42s", "5m3s", "2h5m0s") in words; undefined for less than a minute. */
function ageWords(age: string | undefined): string | undefined {
  const hours = Number(/(\d+)h/.exec(age ?? '')?.[1] ?? 0), minutes = Number(/(\d+)m(?!s)/.exec(age ?? '')?.[1] ?? 0);
  const count = hours || minutes, unit = hours ? 'hour' : 'minute';
  return count ? `${count} ${unit}${count === 1 ? '' : 's'} ago` : undefined;
}
/** What a person needs to know about a list the host did not read just now; a fresh one needs no words. */
export function modelInventoryReuseText(reply: Pick<SourceModelsReply, 'served_from' | 'age'>): string | undefined {
  const age = reply.served_from === 'retained' ? ageWords(reply.age) : undefined;
  return age && `This list of models was read ${age}.`;
}

/** One sentence per fixed host discovery cause (cause_detail). These name what
 * Gormlin observed; a token not listed here is still shown, after the
 * cause_type text, so a known cause is never reduced to a generic sentence. */
const detailText: Readonly<Record<string, string>> = {
  credential_rejected: 'The provider rejected this account’s credential while listing models. Update the key or sign in again in Admin.',
  provider_http_401: 'The provider rejected this account’s credential (HTTP 401). Update the key or sign in again in Admin.',
  provider_http_403: 'The provider refused this account’s credential (HTTP 403). Check the key’s permissions in Admin.',
  provider_http_404: 'The provider’s model-listing endpoint was not found (HTTP 404). Check this route’s base URL in Admin.',
  provider_http_429: 'The provider rate-limited the model listing (HTTP 429). Gormlin lists again on the next refresh.',
  provider_unreachable: 'The provider could not be reached to list models (no HTTP answer).',
  provider_unavailable: 'The provider could not be reached to list models.',
  provider_request_failed: 'The model-listing request failed before any provider status was observed.',
  refresh_timeout: 'The model list request timed out.',
  refresh_cancelled: 'The model listing was cancelled before it finished.',
  route_busy: 'Another model listing for this route is still running.',
  refresh_capacity: 'Too many model listings are running at once; this one was not started.',
  siwc_sign_in_again: 'ChatGPT ended this account’s sign-in. Sign in again: Admin > Providers, this account, Continue with ChatGPT. Its chats and settings stay.',
  credential_absent: 'No credential is available for this account.',
  credential_expired: 'This account’s credential has expired. Sign in again in Admin.',
  route_credential_mismatch: 'This route’s credential changed while the listing ran.',
  invalid_inventory: 'The provider’s model list was malformed or too large to accept.',
  discovery_unsupported: 'This route type has no model-listing protocol in Gormlin. Send still sends the exact model you chose.',
  listing_request_invalid: 'Gormlin could not build the model-listing request from this route’s base URL. Check it in Admin.',
  credential_unavailable: 'The provider runtime held no credential for this listing; it was not sent. Refresh to list again.',
  refresh_interrupted: 'The model listing stopped before it recorded a result. Refresh to list again.',
  authority_unavailable: 'Gormlin’s model-listing service is not running in this host.',
  invalid_route: 'This route is missing an account, route type, credential or configuration revision, so Gormlin cannot list its models.',
  observation_invalid: 'The model listing finished but its recorded result could not be read. Refresh to list again.',
  listing_failed: 'The model listing failed with a cause Gormlin could not name (see the providerhost log for this operation).',
  discovery_failed: 'The model listing failed with a cause Gormlin could not name (see the providerhost log for this operation).',
  runtime_closed: 'Gormlin’s provider runtime is shutting down.',
  binding_missing: 'This route is not active in the provider runtime.',
  mode_mismatch: 'This route’s execution mode does not allow model listing.',
  persistence_failed: 'The model list was read but could not be saved locally.',
};

const causeText: Readonly<Record<SourceModelsCause, string>> = {
  'credential-absent': 'Provider credential is unavailable.',
  'credential-unreadable': 'Provider credential file could not be read.',
  'credential-rejected': 'The provider rejected this account’s credential.',
  'provider-unavailable': 'Provider model listing is unavailable.',
  'inventory-invalid': 'The provider’s model list was invalid.',
  unsupported: 'This route cannot list models.',
};

const quietRefreshCauses = new Set(['revision_stale', 'binding_mismatch', 'route_identity_mismatch', 'lease_unavailable', 'resource_unavailable', 'runtime_unconfirmed']);

/** The most specific sentence the host reply supports; refresh races stay in the host log. */
export function modelInventoryCauseText(cause: SourceModelsCause | undefined, detail?: string): string | undefined {
  if (detail && quietRefreshCauses.has(detail)) return undefined;
  if (detail) {
    if (detailText[detail]) return detailText[detail];
    const status = /^provider_http_(\d{3})$/.exec(detail)?.[1];
    if (status) return Number(status) >= 500
      ? `The provider returned a server error (HTTP ${status}) while listing models.`
      : `The provider answered the model listing with HTTP ${status}.`;
  }
  const base = (cause && causeText[cause]) ?? 'Model inventory is unavailable.';
  // The host restricts cause_detail to ^[a-z0-9_]{1,64}$; an unmapped token
  // is still the most specific evidence, so it is named, never dropped.
  return detail && /^[a-z0-9_]{1,64}$/.test(detail) ? `${base} (cause: ${detail})` : base;
}

/** Per-model provider notes (a model's unavailable_reason). */
const modelNotes: Readonly<Record<string, string>> = {
  'gormlin: gemini_model_retired_http_404': 'Gemini rejected this model for this credential (HTTP 404) · refresh cannot confirm acceptance',
  'ollama: remote_model_prohibited_on_local_route': 'Cloud model · choose cloud connection',
  'ollama: local_model_unavailable_on_cloud_relay': 'Local model · choose local connection',
  'ollama: chat_completion_unsupported': 'Chat not advertised',
  'ollama: model_retired': 'Retired by Ollama',
  'ollama: relay_cloud_disabled': 'Ollama cloud features are off on the local server · enable them in Ollama',
  'ollama: relay_cloud_status_unavailable': 'Local Ollama cloud status unreadable · check Ollama is running',
  // The relay's account check (internal/provider/ollama/relay_status.go) failed
  // while the listing read the cloud switch; a send is refused with the full sentence.
  'ollama: relay_account_mismatch': 'Ollama app signed into another account · see Admin › Providers',
  'ollama: relay_account_unavailable': 'Ollama sign-in not confirmed · sign in to the Ollama app',
  'ollama: model_destination_mismatch': 'Served by a host other than Ollama cloud · not sent through this relay',
  // Gemini inventory (internal/provider/gemini/discovery_capabilities.go): listed
  // for generateContent, but not a model a Gormlin chat can drive.
  'gemini: speech_output_model': 'Speech generation model · not a chat model',
  'gemini: music_output_model': 'Music generation model · not a chat model',
  'gemini: interactions_api_only': 'Interactions API only · not a chat model',
  'gemini: transcription_model': 'Transcription model · not a chat model',
  'gemini: live_audio_model': 'Live audio model · not a chat model',
  'gemini: image_output_model': 'Image generation model · not a chat model',
  'gemini: computer_use_model': 'Computer-use model · needs its own tool',
  'gemini: not_chat_model': 'Not a chat model',
};

/** Human text for a known per-model note code, else undefined. */
export function modelNoteText(note: string | undefined): string | undefined {
  if (note === undefined) return undefined;
  const trimmed = note.trim();
  // OpenAI non-chat families (internal/onboardingkey/discovery_openai.go).
  const openai = /^openai: chat_unsupported_([a-z_]+)$/.exec(trimmed)?.[1];
  if (openai) return `${openai.replace(/_/g, ' ')} model · not a chat model`;
  return modelNotes[trimmed];
}
