import { CodedMessage } from '../shell/CodedMessage';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { createPersistentFailureProbe } from '../diagnostic/persistentFailure';
import { subscribePushedRead } from '../bridge/stateTopic';
import { bridgeFailureText } from '../bridge/bridgeFailureText';
import { useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import type { HostClient } from '../bridge/client';
import type { GoalAction, GoalView } from '../bridge/generated/goals.gen';
import type { GoalCommandDraft } from '../bridge/goalsClient';
import type { ConversationCatalogEntry, ConversationCoordinate } from '../bridge/generated/conversation.gen';
import { GoalCard } from './GoalCard';
import { GoalEfficiencyPanel } from './GoalEfficiencyPanel';
import { goalIsLive, goalSourceChat } from './goalSummary';
import { GoalsEditor, type GoalDraft } from './GoalsEditor';
import { inputMethodOwnsKey } from '../primitives/keyboard/inputMethodKey';
import { useMovablePanel } from '../primitives/drag/useMovablePanel';
import './GoalsPanel.css';

type Props = { readonly client: HostClient; readonly coordinate: ConversationCoordinate | null; readonly enabled: boolean; readonly accountingReady: boolean;
  readonly catalog: readonly ConversationCatalogEntry[] };
type PanelView = { readonly kind: 'list' } | { readonly kind: 'create'; readonly prefill?: GoalView } | { readonly kind: 'edit'; readonly goal: GoalView } | { readonly kind: 'efficiency'; readonly goal: GoalView };
type Scope = { readonly conversation_id: string; readonly standing_agent_id: string };
const commandId = (): string => globalThis.crypto.randomUUID();

function goalBelongsToConversation(goal: GoalView, conversationID: string): boolean {
  if (goal.target.original.conversation_id === conversationID || goal.target.current.conversation_id === conversationID) return true;
  return goal.target.successor_links.some((link) => link.predecessor.conversation_id === conversationID || link.successor.conversation_id === conversationID);
}

export function GoalsPanel({ client, coordinate, enabled, accountingReady, catalog }: Props) {
  const [open, setOpen] = useState(false);
  const [goals, setGoals] = useState<readonly GoalView[]>([]);
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);
  const [view, setView] = useState<PanelView>({ kind: 'list' });
  const [earlierOpen, setEarlierOpen] = useState(false);
  const trigger = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  // The panel is dragged by its header; its place is remembered.
  const movable = useMovablePanel(panel, 'gormlin.goals.panel.position', open);
  const currentScope = useRef({ key: '', epoch: 0 });
  const requestsInFlight = useRef(new Set<string>());
  // Both background reads report once the same cause has persisted, never on a
  // transient failure that clears (diagnostic/persistentFailure.ts).
  const countFailure = useMemo(() => createPersistentFailureProbe({ event: 'goals.read.failed', surface: 'shell',
    report: reportActiveUIEvent, fields: { effect: 'last goal count kept', read: 'closed trigger count', unfinished_only: true,
      recovery: 'next jobs or global_work push' } }), []);
  const listFailure = useMemo(() => createPersistentFailureProbe({ event: 'goals.read.failed', surface: 'shell',
    report: reportActiveUIEvent, fields: { effect: 'last goals kept', recovery: 'next jobs or global_work push' } }), []);
  const scope: Scope | null = coordinate ? {
    conversation_id: coordinate.conversation_id,
    standing_agent_id: coordinate.standing_agent_id,
  } : null;
  const scopeKey = scope ? `${scope.conversation_id}\u0000${scope.standing_agent_id}` : '';
  if (currentScope.current.key !== scopeKey) currentScope.current = { key: scopeKey, epoch: currentScope.current.epoch + 1 };
  const visibleGoals = goals.filter((goal) => goalBelongsToConversation(goal, scope?.conversation_id ?? ''));
  // Live goals are the current ones, by the same rule the in-chat card uses; completed and stopped goals are earlier ones.
  const liveGoals = visibleGoals.filter((goal) => goalIsLive(goal) && goal.target.current.conversation_id === scope?.conversation_id);
  const earlierGoals = visibleGoals.filter((goal) => !goalIsLive(goal));
  // Unfinished goals of this agent that live in another chat (or one that was archived): each can be moved here.
  const elsewhereGoals = scope ? goals.filter((goal) => goalIsLive(goal) && goal.target.standing_agent_id === scope.standing_agent_id
    && goal.target.current.conversation_id !== scope.conversation_id) : [];
  const [elsewhereOpen, setElsewhereOpen] = useState(false);
  // The closed trigger's count of current goals; while the panel is open it follows the panel's own list.
  const [closedCount, setClosedCount] = useState(0);
  const triggerCount = open ? liveGoals.length : closedCount;
  useEffect(() => { if (open) setClosedCount(liveGoals.length); }, [open, liveGoals.length]);

  // The closed trigger shows only a count, so it reads what the in-chat goal card reads: this chat's unfinished goals in
  // the current projection (no receipts, history or accounting; completed goals are not opened). The detail of every
  // goal is read only while the panel is open.
  const refreshCount = async (key: string, target: Scope) => {
    const epoch = currentScope.current.epoch;
    try {
      const result = await client.readGoals(target, { allPages: true, thisConversation: true, unfinishedOnly: true, projection: 'summary' });
      if (currentScope.current.key === key && currentScope.current.epoch === epoch) {
        setClosedCount(result.goals.filter((goal) => goalIsLive(goal) && goalBelongsToConversation(goal, target.conversation_id)).length);
      }
    } catch (reason) {
      countFailure.fail(bridgeFailureText(reason));
      return;
    }
    countFailure.ok();
  };

  const refresh = async (key: string, target: Scope, quiet = false) => {
    const epoch = currentScope.current.epoch;
    if (requestsInFlight.current.has(key)) {
      if (quiet) return;
      // A full read follows a command that just changed a goal; a read already in flight began before it, so wait for that one and read again.
      for (let waited = 0; requestsInFlight.current.has(key) && waited < 5000; waited += 50) await new Promise((resolve) => setTimeout(resolve, 50));
      if (requestsInFlight.current.has(key)) return;
    }
    requestsInFlight.current.add(key);
    try {
      const result = await client.readGoals(target, { allPages: !quiet });
      if (currentScope.current.key === key && currentScope.current.epoch === epoch) {
        setGoals((previous) => {
          if (!quiet) return result.goals;
          const updates = new Map(result.goals.map((goal) => [goal.goal_id, goal]));
          const merged = previous.map((goal) => updates.get(goal.goal_id) ?? goal);
          const existing = new Set(merged.map((goal) => goal.goal_id));
          return [...result.goals.filter((goal) => !existing.has(goal.goal_id)), ...merged];
        });
      }
    } catch (reason) {
      // A failed read keeps the last goals on screen and is one record once the same cause persists;
      // the next push reads again.
      listFailure.fail(bridgeFailureText(reason));
      return;
    } finally {
      requestsInFlight.current.delete(key);
    }
    listFailure.ok();
  };

  useEffect(() => {
    setGoals([]);
    setError('');
    setSaving(false);
    setView({ kind: 'list' });
    setEarlierOpen(false);
    setClosedCount(0);
  }, [scopeKey]);

  // The trigger lives in the top bar on every page, so its count is kept whenever the host is ready: closed, by the cheap
  // count read (the subscription's first read and every jobs/global_work push, so pause, resume and complete move it);
  // open, by the full detail read, which opening runs over every page.
  useEffect(() => {
    if (!scope || !enabled) return;
    if (!open) return subscribePushedRead(client, ['jobs', 'global_work'], () => refreshCount(scopeKey, scope), { minGapMs: 1000 });
    void refresh(scopeKey, scope);
    return subscribePushedRead(client, ['jobs', 'global_work'], async () => { await refresh(scopeKey, scope, true); }, { minGapMs: 1000 });
  }, [open, scopeKey, enabled]);

  useEffect(() => {
    if (!open) return;
    const keydown = (event: KeyboardEvent) => {
      // Esc that cancels an input method's composition in a goal field keeps the panel and the draft.
      if (inputMethodOwnsKey(event, 'goals_panel', 'shell')) return;
      if (event.key === 'Escape') {
        event.preventDefault();
        setOpen(false);
        setView({ kind: 'list' });
        trigger.current?.focus();
      }
    };
    // No click-away close (Jeff, 2026-11-22 15:15 PT): he pastes a goal in pieces from
    // another window, and closing on click-away unmounted the editor and lost the draft.
    // The panel closes only on Esc, its close button or the Goals trigger.
    document.addEventListener('keydown', keydown);
    return () => {
      document.removeEventListener('keydown', keydown);
    };
  }, [open]);

  const apply = async (targetScope: Scope, key: string, command: GoalCommandDraft) => {
    const epoch = currentScope.current.epoch;
    setSaving(true);
    setError('');
    try {
      const receipt = await client.applyGoal(targetScope, command);
      if (currentScope.current.key !== key || currentScope.current.epoch !== epoch) return;
      setView({ kind: 'list' });
      await refresh(key, targetScope);
      if (receipt.follow_up_failure && currentScope.current.key === key && currentScope.current.epoch === epoch) {
        setError(`Goal change saved. ${receipt.follow_up_failure.cause}`);
      }
    } catch (reason) {
      if (currentScope.current.key === key && currentScope.current.epoch === epoch) setError(bridgeFailureText(reason) || 'The goal change could not be saved.');
    } finally {
      if (currentScope.current.key === key && currentScope.current.epoch === epoch) setSaving(false);
    }
  };

  const save = (draft: GoalDraft) => {
    if (!scope) return;
    const editing = view.kind === 'edit' ? view.goal : null;
    const spec = {
      objective: draft.objective,
      completion_criteria: draft.completionCriteria,
      constraints: draft.constraints,
      permissions: draft.permissions,
      ...(draft.budgets.length ? { budgets: draft.budgets } : {}),
      // Editing keeps the goal's checklist as it stands; reopening starts the same list over.
      ...(editing ? { steps: editing.spec.steps ?? [] } : view.kind === 'create' && view.prefill?.spec.steps
        ? { steps: view.prefill.spec.steps.map((step) => ({ text: step.text, status: 'pending' as const })) } : {}),
    };
    const command: GoalCommandDraft = {
      schema_version: 'gormlin.goals.apply.v1', command_id: commandId(), action: editing ? 'revise' : 'create',
      ...(editing ? { goal_id: editing.goal_id, goal_revision: editing.revision } : {}), spec,
    };
    void apply(scope, scopeKey, command);
  };

  const act = (goal: GoalView, action: Extract<GoalAction, 'pause' | 'resume' | 'stop'>) => {
    if (!scope) return;
    // Pause, stop and resume name the goal and nothing else: they act on its latest state, with no revision to go stale.
    void apply(scope, scopeKey, { schema_version: 'gormlin.goals.apply.v1', command_id: commandId(), action, goal_id: goal.goal_id });
  };

  const moveHere = (goal: GoalView) => {
    if (!scope) return;
    void apply(scope, scopeKey, { schema_version: 'gormlin.goals.apply.v1', command_id: commandId(), action: 'move',
      goal_id: goal.goal_id, move_to_conversation_id: scope.conversation_id });
  };

  const renderCard = (goal: GoalView, elsewhere = false) => scope && <GoalCard key={`${scopeKey}\u0000${goal.goal_id}`}
    client={client} scope={scope} goal={goal} busy={saving} accountingReady={accountingReady}
    onEdit={(selected) => { setError(''); setView({ kind: 'edit', goal: selected }); }}
    onReopen={(selected) => { setError(''); setView({ kind: 'create', prefill: selected }); }}
    onEfficiency={(selected) => { setError(''); setView({ kind: 'efficiency', goal: selected }); }} onAction={act}
    {...(elsewhere ? { onMoveHere: moveHere, sourceChat: goalSourceChat(goal, catalog) } : {})} />;

  return <>
    <button ref={trigger} type="button" className="goals__trigger target-size" aria-expanded={open} aria-controls="goals-panel"
      aria-label={triggerCount ? `Goals, ${triggerCount} current` : 'Goals'} title="Goals"
      disabled={!enabled} onClick={() => setOpen((value) => !value)}>
      <svg className="goals__triggerIcon" width="14" height="14" viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false"><path d="M4.5 17.5V3M4.5 4h10l-2.2 3.6 2.2 3.6h-10" /></svg>
      <span className="goals__triggerLabel">Goals</span>
      {triggerCount ? <span className="goals__triggerCount" aria-hidden="true">{triggerCount}</span> : null}
    </button>
    {open && createPortal(<div className="goals__scrimless" ref={panel} id="goals-panel" role="dialog" aria-label="Persistent goals" style={movable.style} data-moved={movable.moved || undefined}>
      <header className="goals__header goals__header--movable" {...movable.dragProps} tabIndex={0}
        aria-label="Goals panel header. To move the panel, use the arrow keys (Shift for bigger steps); Home puts it back"
        onKeyDown={(event) => { if (event.target === event.currentTarget) movable.keyProps.onKeyDown(event); }}><h2>Goals</h2>
        <button className="goals__close" type="button" aria-label="Close goals" title="Close goals (Esc)" onClick={() => {
          setOpen(false); setView({ kind: 'list' }); trigger.current?.focus();
        }}><svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden="true" focusable="false"><path d="M3.5 3.5l9 9M12.5 3.5l-9 9" /></svg></button></header>
      {!scope ? <p role="status">Open a conversation to manage its goals.</p>
        : view.kind === 'efficiency' ? <GoalEfficiencyPanel client={client} goal={view.goal} scope={scope} onClose={() => {
          setView({ kind: 'list' });
          window.requestAnimationFrame(() => panel.current?.querySelector('button')?.focus());
        }} />
          : view.kind !== 'list' ? <GoalsEditor mode={view.kind} goal={view.kind === 'edit' ? view.goal : view.prefill ?? null} busy={saving} error={error}
          onSave={save} onCancel={() => { setView({ kind: 'list' }); setError(''); }} />
          : <>
            <div className="goals__toolbar"><span>{liveGoals.length > 0 ? `${liveGoals.length} current ${liveGoals.length === 1 ? 'goal' : 'goals'}` : null}</span>
              <button className="goals__button goals__button--primary" type="button" onClick={() => { setError(''); setView({ kind: 'create' }); }}>New goal</button>
            </div>
            {error && <p className="goals__error" role="alert"><CodedMessage text={error} /></p>}
            {liveGoals.length === 0 && earlierGoals.length > 0 && <p className="goals__hint">No current goals.</p>}
            {liveGoals.map((goal) => renderCard(goal))}
            {elsewhereGoals.length > 0 && <section className="goals__earlier">
              <button type="button" className="goals__button goals__earlier-toggle" aria-expanded={elsewhereOpen} aria-controls="goals-elsewhere-list"
                onClick={() => setElsewhereOpen((value) => !value)}><span aria-hidden="true">{elsewhereOpen ? '▾' : '▸'} </span>Goals in other chats ({elsewhereGoals.length})</button>
              <div id="goals-elsewhere-list" hidden={!elsewhereOpen}>{elsewhereOpen && elsewhereGoals.map((goal) => renderCard(goal, true))}</div>
            </section>}
            {earlierGoals.length > 0 && <section className="goals__earlier">
              <button type="button" className="goals__button goals__earlier-toggle" aria-expanded={earlierOpen} aria-controls="goals-earlier-list"
                onClick={() => setEarlierOpen((value) => !value)}><span aria-hidden="true">{earlierOpen ? '▾' : '▸'} </span>Earlier goals ({earlierGoals.length})</button>
              <div id="goals-earlier-list" hidden={!earlierOpen}>{earlierOpen && earlierGoals.map((goal) => renderCard(goal))}</div>
            </section>}
          </>}
    </div>, document.body)}
  </>;
}
