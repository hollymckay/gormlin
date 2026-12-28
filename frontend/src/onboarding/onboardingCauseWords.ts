/**
 * Words for the causes a person can see. The host's code stays in the diagnostic
 * event that reports the failure; the screen shows only the word here.
 */
const CAUSE_WORDS: Readonly<Record<string, string>> = {
  enrolled_route_not_observed: 'the provider route is not listed yet',
  onboarding_route_identity_unobserved: 'the chosen model is not tied to a listed route yet',
  inventory_not_observed: 'the model list was not returned',
  setup_transport_unavailable: 'Gormlin could not reach the host',
  host_restarted: 'Gormlin was restarted before it answered; press Continue again',
  disconnected: 'the connection to Gormlin ended',
  setup_reply_invalid: 'the host reply was not usable',
  config_transport_unavailable: 'Gormlin could not reach its settings',
  config_reply_invalid: 'the settings reply was not usable',
  'ERR-CONFIG-STALE': 'settings changed while saving; try again',
  'credential-absent': 'credential not available',
  'credential-unreadable': 'credential file unreadable',
  'credential-rejected': 'credential rejected',
  'provider-unavailable': 'provider not reachable',
  'inventory-invalid': 'model list invalid',
  'endpoint-unreachable': 'endpoint not reachable',
  'observation-unavailable': 'could not observe',
  unsupported: 'not supported',
};

/** The words for a cause. A cause this screen has no words for is shown as the host sent it: a raw cause beats a hidden one. */
export function causeWords(cause: string): string {
  return CAUSE_WORDS[cause] ?? cause;
}
