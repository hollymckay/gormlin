import type { LastingRequests } from './acrossDrops';
import { HeartbeatControlSchema } from './generated/heartbeat.gen';
import type {
  HeartbeatBulkResult, HeartbeatControlAction, HeartbeatControlReply, HeartbeatOccurrence, HeartbeatPrepared,
  HeartbeatReleaseCommand, HeartbeatSchedule, HeartbeatScheduleCreate, HeartbeatScheduleDelete, HeartbeatScheduleUpdate,
} from './generated/heartbeat.gen';

// Replies come from Gormlin's own host and are typed by the generated wire layer
// (go run ./tools/wiregen), so they are not re-validated here. A reply that lacks
// the one body its action promises is a host fault and is surfaced as one.
export function heartbeatRequests({ setting, once }: LastingRequests) {
  const call = async (kind: 'query' | 'command', action: HeartbeatControlAction, payload: Record<string, unknown> = {}): Promise<HeartbeatControlReply> => {
    const reply = (await (kind === 'query' || action === 'pause_all' || action === 'resume_all' ? setting : once)(kind, HeartbeatControlSchema, { action, ...payload }, [HeartbeatControlSchema])) as HeartbeatControlReply;
    if (reply.action !== action) throw new Error(`The host answered a different heartbeat action (${reply.action}) than asked (${action}).`);
    return reply;
  };
  const need = <T>(value: T | undefined, what: string): T => {
    if (value === undefined) throw new Error(`The host heartbeat reply had no ${what}.`);
    return value;
  };
  return {
    async heartbeatPrepareExisting(schedule_id: string): Promise<HeartbeatPrepared> {
      return need((await call('query', 'prepare_existing', { schedule_id })).prepared, 'prepared schedule');
    },
    async heartbeatPrepare(standing_agent_id: string): Promise<HeartbeatPrepared> {
      return need((await call('query', 'prepare', { standing_agent_id })).prepared, 'prepared agent');
    },
    async heartbeatList(): Promise<readonly HeartbeatSchedule[]> {
      const result: HeartbeatSchedule[] = []; let cursor = '';
      const seen = new Set<string>();
      while (true) {
        const page = need((await call('query', 'list', { cursor, limit: 100 })).schedule_page, 'schedule page');
        result.push(...page.schedules);
        if (!page.has_more) return result;
        if (!page.next_cursor || seen.has(page.next_cursor)) throw new Error('The host heartbeat list did not advance its cursor.');
        seen.add(page.next_cursor);
        cursor = page.next_cursor;
      }
    },
    async heartbeatOccurrences(schedule_id: string): Promise<{ occurrences: readonly HeartbeatOccurrence[]; hasMore: boolean }> {
      const page = need((await call('query', 'occurrences', { schedule_id, limit: 20 })).occurrence_page, 'occurrence page');
      return { occurrences: page.occurrences, hasMore: page.has_more };
    },
    async heartbeatCreate(command: HeartbeatScheduleCreate): Promise<HeartbeatSchedule> {
      return need((await call('command', 'create', { create: command })).schedule, 'saved schedule');
    },
    async heartbeatUpdate(command: HeartbeatScheduleUpdate): Promise<HeartbeatSchedule> {
      return need((await call('command', 'update', { update: command })).schedule, 'saved schedule');
    },
    async heartbeatDelete(command: HeartbeatScheduleDelete): Promise<void> { await call('command', 'delete', { delete: command }); },
    async heartbeatPauseAll(): Promise<HeartbeatBulkResult> { return need((await call('command', 'pause_all')).result, 'bulk result'); },
    async heartbeatResumeAll(): Promise<HeartbeatBulkResult> { return need((await call('command', 'resume_all')).result, 'bulk result'); },
    async heartbeatRelease(command: HeartbeatReleaseCommand, _scheduleId: string): Promise<HeartbeatOccurrence> {
      return need((await call('command', 'release', { release: command })).occurrence, 'released occurrence');
    },
  };
}
