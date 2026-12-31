import { SchemaAlertsApply, SchemaAlertsRead } from './generated/alerts.gen';
import type { AlertApplyReceipt, AlertPreferenceCommand, AlertsView } from './generated/alerts.gen';

type Request = (kind: string, schema: string, payload: Record<string, unknown>, replies: readonly string[], deadlineMs?: number) => Promise<unknown>;

export interface AlertsClient {
  readonly readLiveAlerts: () => Promise<AlertsView>;
  readonly readAlerts: () => Promise<AlertsView>;
  readonly applyAlertPreference: (payload: AlertPreferenceCommand) => Promise<AlertApplyReceipt>;
}

// Replies come from Gormlin's own host and are typed by the generated wire
// layer (go run ./tools/wiregen), so they are not re-validated here.
export function alertsRequests(request: Request): AlertsClient {
  return {
    async readLiveAlerts() { return (await request('query', SchemaAlertsRead, { live: true }, [SchemaAlertsRead], 30_000)) as AlertsView; },
    async readAlerts() { return (await request('query', SchemaAlertsRead, {}, [SchemaAlertsRead], 30_000)) as AlertsView; },
    async applyAlertPreference(payload) { return (await request('command', SchemaAlertsApply, { ...payload }, [SchemaAlertsApply], 30_000)) as AlertApplyReceipt; },
  };
}
