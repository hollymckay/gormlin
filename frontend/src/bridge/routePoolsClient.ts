import type { LastingRequests } from './acrossDrops';
import { SchemaPools } from './generated/routePools.gen';
import type { AutoView, DeciderStatus, Member, Pool, PoolsReply, PoolsRequest, RouteModelIntent, VendorOrder } from './generated/routePools.gen';

/** One exact account, route and model (the same fields a model chip choice carries), its effort and its level (0-3). */
export type RoutePoolMember = Member;
export type RoutePool = Pool;
/** Auto for one account route: the current model of each of the project lead's four tiers the route lists (one per level), the
 * models it leaves out and why, the decision model's status, or the exact reason it cannot route. */
export type RouteAutoView = AutoView;
/** The operator's vendor preference for Auto, most preferred first (saved, or Gormlin's default). */
export type RouteVendorOrder = VendorOrder;
/** The local decision model (tev1 on the operator's Ollama): ready, or why not, and the latest Download. */
export type RouteDeciderStatus = DeciderStatus;

/** Fired on window after Admin changes a pool, so open model menus reload the list. */
export const ROUTE_POOLS_CHANGED = 'gormlin:route-pools-changed';

// Replies come from Gormlin's own host and are typed by the generated wire
// layer (go run ./tools/wiregen), so they are not re-validated here.
export function routePoolsRequests({ setting, once }: LastingRequests) {
  const ask = async (kind: 'query' | 'command', payload: PoolsRequest): Promise<PoolsReply> =>
    (await (kind === 'query' || payload.action === 'save_vendor_order' || payload.action === 'save' && payload.pool?.pool_id ? setting : once)(kind, SchemaPools, { ...payload }, [SchemaPools])) as PoolsReply;
  const call = async (kind: 'query' | 'command', payload: PoolsRequest): Promise<readonly RoutePool[]> => (await ask(kind, payload)).pools;
  return {
    routePoolsList: (): Promise<readonly RoutePool[]> => call('query', { action: 'list' }),
    /** Saves (empty pool_id creates) and returns the full list; the host refuses a bad pool with its cause. */
    routePoolSave: (pool: RoutePool): Promise<readonly RoutePool[]> =>
      call('command', { action: 'save', command_id: crypto.randomUUID(), pool }),
    routePoolDelete: (poolId: string): Promise<readonly RoutePool[]> =>
      call('command', { action: 'delete', command_id: crypto.randomUUID(), pool_id: poolId }),
    /** Auto for the account route of an Auto choice (pool_id "auto"), built by the host from that route's models. */
    routePoolAuto: async (choice: RouteModelIntent): Promise<RouteAutoView> => {
      const reply = await ask('query', { action: 'auto', route_model: choice });
      if (!reply.auto) throw new Error('the host reply carried no Auto view');
      return reply.auto;
    },
    /** The vendor preference Auto picks by when one route lists several current models at one level. */
    routeVendorOrder: async (): Promise<RouteVendorOrder> => {
      const reply = await ask('query', { action: 'list' });
      if (!reply.vendor_order) throw new Error('the host reply carried no vendor preference');
      return reply.vendor_order;
    },
    /** Saves the vendor preference (an empty list goes back to the default) and returns the effective order. */
    routeVendorOrderSave: async (vendors: readonly string[]): Promise<RouteVendorOrder> => {
      const reply = await ask('command', { action: 'save_vendor_order', command_id: crypto.randomUUID(), vendor_order: [...vendors] });
      if (!reply.vendor_order) throw new Error('the host reply carried no vendor preference');
      return reply.vendor_order;
    },
    /** The decision model's status alone (Admin's Auto setup row): ready, or the cause, and the latest download. */
    routeDeciderStatus: async (): Promise<RouteDeciderStatus> => {
      const reply = await ask('query', { action: 'decider' });
      if (!reply.decider) throw new Error('the host reply carried no decision model status');
      return reply.decider;
    },
    /** The operator's Download action: the host starts pulling the pinned decision model through the local Ollama. */
    routePoolPullDecisionModel: async (): Promise<RouteDeciderStatus> => {
      const reply = await ask('command', { action: 'pull_decision_model', command_id: crypto.randomUUID() });
      if (!reply.decider) throw new Error('the host reply carried no decision model status');
      return reply.decider;
    },
  };
}
