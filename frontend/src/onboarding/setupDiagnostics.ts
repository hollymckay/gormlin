/** Classified causes only; arbitrary host/transport bodies never become UI logs. */
export function setupCause(value: unknown): string {
  const row = value !== null && typeof value === 'object' ? value as Record<string, unknown> : {};
  const nested = row.underlying_cause !== null && typeof row.underlying_cause === 'object' ? row.underlying_cause as Record<string, unknown> : {};
  const cause = row.cause_type ?? nested.type ?? row.code;
  return typeof cause === 'string' && /^[a-zA-Z0-9_-]{1,96}$/.test(cause) ? cause : value instanceof Error ? 'setup_reply_invalid' : 'setup_transport_unavailable';
}

// User-facing explanations are limited to host-classified causes. Keep the
// original token in diagnostics; never display an arbitrary transport body.
const ollamaCauses: Readonly<Record<string, string>> = {
  observation_pending: 'The server check is still in progress.',
  cancel_requested: 'Cancellation was requested.',
  interrupted: 'The setup was interrupted.',
  host_shutdown: 'The host stopped before setup finished.',
  setup_changed: 'Setup changed. Review the current action.',
  configuration_changed: 'Settings changed. Review the current action.',
  configuration_stale: 'Settings changed. Review the current action.',
  'ERR-CONFIG-STALE': 'Settings changed. Review the current action.',
  embedding_remote: 'The configured server reports this model is routed remotely. Choose another model.',
  model_not_local: 'The server did not report a locally available model. Check the model and try again.',
  embedding_missing: 'The configured model is not listed on this server.',
  endpoint_unavailable: 'The configured Ollama server did not respond. Check the server and try again.',
  endpoint_rejected: 'The configured Ollama server rejected the request. Check the server and try again.',
  stream_terminal_lost: 'The download ended before Gormlin saw a result. Try again.',
  installer_signature_invalid: 'The downloaded installer could not be verified. Check the source before retrying.',
  installer_failed: 'The installer did not finish successfully. Check its result before retrying.',
  installer_transport_error: 'The installer could not be downloaded. Check the connection and try again.',
  installer_staging_failed: 'The installer could not be staged. Check disk space and permissions.',
  install_staging_failed: 'The installer could not be staged. Check disk space and permissions.',
  install_staging_unsupported: 'The temporary folder uses a network path or a redirected directory that setup cannot safely use. Choose a local temporary folder and check again.',
  installer_archive_invalid: 'The installer archive could not be verified or read. Download it again.',
  installer_archive_unavailable: 'The installer archive could not be opened. Check the download and try again.',
  installer_contents_unavailable: 'The installer did not contain the expected files. Check the download before retrying.',
  installer_mount_failed: 'The installer image could not be opened. Check the download and try again.',
  install_publish_failed: 'Ollama could not be installed at the selected location. Check permissions and available space.',
  install_copy_failed: 'Ollama could not be copied into place. Check permissions and available space.',
  install_path_unavailable: 'The installation location is unavailable. Check the location and permissions.',
  install_location_unavailable: 'The installation location is unavailable. Check the location and permissions.',
  install_incomplete: 'The existing Ollama installation is incomplete. Repair it before trying again.',
  install_target_exists: 'The installation location is already occupied. Check it before retrying.',
  install_launch_failed: 'Ollama could not be started. Start it separately, then return to this window.',
  daemon_not_answering: 'Ollama was started but did not answer within 5 minutes. You can try again.',
  daemon_start_failed: 'Ollama did not stay running. Start it separately, then return to this window.',
  process_cleanup_unconfirmed: 'Gormlin could not confirm that the started Ollama process stopped. Check it before trying again.',
  staging_cleanup_unconfirmed: 'Some setup files may be left in the temporary folder. Remove them before trying again.',
  owned_endpoint_unsupported: 'Gormlin cannot start a local Ollama server at this HTTPS, proxy-path, or unsupported address. Install or start the configured server separately.',
  macos_custom_endpoint_manual: 'Install Ollama if needed, start it at the configured address on macOS, then return to this window.',
  unsupported_platform: 'Automatic installation is unavailable on this platform.',
  unsupported_architecture: 'Automatic installation is unavailable for this processor.',
  unsupported_os_version: 'This operating system version is not supported by the installer.',
  os_version_unavailable: 'The operating system version could not be confirmed.',
  minimum_os_unavailable: 'The installer requirements could not be confirmed.',
};

export function ollamaSetupCauseText(cause: string): string {
  if (ollamaCauses[cause]) return ollamaCauses[cause];
  if (/^installer_http_status_[0-9]{3}$/.test(cause)) return 'The installer download was rejected. Check the connection and try again.';
  return 'Setup could not be completed. Try again.';
}
