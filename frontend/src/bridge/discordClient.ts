import type { LastingRequests } from './acrossDrops';
import { SchemaDiscordAdminApply, SchemaDiscordAdminRead, SchemaDiscordDeliveryHistory, SchemaDiscordDeliveryReroute } from './generated/discord.gen';
import type { DiscordAdminApply, DiscordAdminReceipt, DiscordAdminSettings, DiscordDelivery, DiscordDeliveryHistoryPage, DiscordDeliveryHistoryQuery, DiscordDeliveryReroute } from './generated/discord.gen';

export type { DiscordAdminReceipt, DiscordAdminSettings, DiscordDelivery, DiscordDeliveryHistoryPage } from './generated/discord.gen';

export interface DiscordAdminClient {
  readonly readDiscordAdmin: () => Promise<DiscordAdminSettings>;
  readonly applyDiscordAdmin: (settings: Omit<DiscordAdminApply, 'command_id'>) => Promise<DiscordAdminReceipt>;
  readonly readDiscordDeliveryHistory: (beforeDeliveryId?: string) => Promise<DiscordDeliveryHistoryPage>;
  readonly rerouteDiscordDelivery: (deliveryId: string) => Promise<DiscordDelivery>;
}

// Replies come from Gormlin's own host and are typed by the generated wire
// layer (go run ./tools/wiregen), so they are not re-validated here.
export function discordRequests({ setting: request, once }: LastingRequests): DiscordAdminClient {
  return {
    async readDiscordAdmin() { return (await request('query', SchemaDiscordAdminRead, {}, [SchemaDiscordAdminRead], 20_000)) as DiscordAdminSettings; },
    async applyDiscordAdmin(settings) {
      const body: DiscordAdminApply = { command_id: crypto.randomUUID(), ...settings };
      return (await request('command', SchemaDiscordAdminApply, { ...body }, [SchemaDiscordAdminApply], 20_000)) as DiscordAdminReceipt;
    },
    async readDiscordDeliveryHistory(beforeDeliveryId) {
      const body: DiscordDeliveryHistoryQuery = beforeDeliveryId ? { before_delivery_id: beforeDeliveryId, limit: 25 } : { limit: 25 };
      return (await request('query', SchemaDiscordDeliveryHistory, { ...body }, [SchemaDiscordDeliveryHistory], 20_000)) as DiscordDeliveryHistoryPage;
    },
    async rerouteDiscordDelivery(deliveryId) {
      const body: DiscordDeliveryReroute = { command_id: crypto.randomUUID(), delivery_id: deliveryId };
      return (await once('command', SchemaDiscordDeliveryReroute, { ...body }, [SchemaDiscordDeliveryReroute], 20_000)) as DiscordDelivery;
    },
  };
}
