import { SchemaPricingRead, SchemaPricingRecalculate, SchemaPricingRefresh, SchemaPricingStatus } from '../bridge/generated/pricing.gen';
import type {
  PricingEstimate, PricingRefreshReply, PricingSnapshot, PricingSnapshotMetadataPage, PricingStatusReply, PricingVendor,
} from '../bridge/generated/pricing.gen';

type Request = (kind: string, schema: string, payload: Record<string, unknown>, replies: readonly string[], timeout?: number) => Promise<unknown>;

export interface PricingClient {
  pricingStatus(): Promise<PricingStatusReply>;
  pricingSnapshots(vendor_id: PricingVendor, cursor?: string): Promise<PricingSnapshotMetadataPage>;
  pricingSnapshot(snapshot_id: string): Promise<PricingSnapshot>;
  pricingEstimate(estimate_id: string): Promise<PricingEstimate>;
  refreshPricing(vendor_id: PricingVendor): Promise<PricingRefreshReply>;
  recalculatePricing(estimate_id: string, snapshot_id: string): Promise<PricingEstimate>;
}

export const pricingVendorName = (vendor: string): string =>
  vendor === 'openai' ? 'OpenAI' : vendor === 'anthropic' ? 'Anthropic' : vendor === 'ollama' ? 'Ollama' : vendor === 'fireworks' ? 'Fireworks' : 'Gemini';

const read = (request: Request, action: string, fields: Record<string, unknown> = {}): Promise<unknown> =>
  request('query', SchemaPricingRead, { action, ...fields }, [SchemaPricingRead], 15_000);

// Replies come from Gormlin's own host and are typed by the generated wire
// layer (go run ./tools/wiregen), so they are not re-validated here.
export function pricingRequests(request: Request): PricingClient {
  return {
    async pricingStatus() { return (await request('query', SchemaPricingStatus, {}, [SchemaPricingStatus], 10_000)) as PricingStatusReply; },
    async pricingSnapshots(vendor_id, cursor) {
      const page = (await read(request, 'snapshots', { vendor_id, limit: 20, ...(cursor === undefined ? {} : { cursor }) })) as PricingSnapshotMetadataPage;
      if (page.vendor_id !== vendor_id || page.snapshots.some((item) => item.vendor_id !== vendor_id)) throw new Error('Pricing snapshot page does not match the requested vendor.');
      return page;
    },
    async pricingSnapshot(snapshot_id) { return (await read(request, 'snapshot', { snapshot_id })) as PricingSnapshot; },
    async pricingEstimate(estimate_id) { return (await read(request, 'estimate', { estimate_id })) as PricingEstimate; },
    async refreshPricing(vendor_id) { return (await request('command', SchemaPricingRefresh, { vendor_id }, [SchemaPricingRefresh], 50_000)) as PricingRefreshReply; },
    async recalculatePricing(estimate_id, snapshot_id) {
      return (await request('command', SchemaPricingRecalculate, { estimate_id, snapshot_id }, [SchemaPricingRecalculate], 15_000)) as PricingEstimate;
    },
  };
}
