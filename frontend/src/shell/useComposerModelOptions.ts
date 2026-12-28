import { ComposerModelObserver } from './composerModelObserver';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { createPushedReadController } from '../bridge/stateTopic';
import type { ProviderTopologyObservation } from '../admin/providerTopologyObservation';
import type { ComposerManualRoute, ComposerModelOption } from './composerModelOptionTypes';
import { subscribeRouteModelInventory } from '../bridge/routeModelInventoryEvents';
import { subscribeProviderModelInvalidation } from '../bridge/providerModelInvalidationEvents';
import { unverifiedRouteChoiceFor } from '../bridge/routeModelChoices';
import { sameRouteModel, sameRouteModelSelection, type RouteModelChoice } from './routeModelChoice';
import { inventoryScope, inventoryMatches, pushedInventory, routeCause, failureText, type Inventory } from './composerModelInventory';
import type { AgentModelPreference } from './agentModelPreference';
import { useComposerAgentPreference } from './useComposerAgentPreference';
import { activateComposerModelOption, composerModelOption, composerModelOptionKey as optionKey, MODEL_PROVIDER_DISABLED_NOTICE, MODEL_PROVIDER_REMOVED_NOTICE, MODEL_ROUTE_REMOVED_NOTICE } from './composerModelOption';
import { composerModelNote, isChatCapableModel } from './composerModelReason';
import { composerPickerEvents, pickerDebugSelected, pickerRefusalEvent } from './composerModelDiagnostics';
import type { SelectRouteModel } from './composerModelOptionTypes';
export type { ComposerManualRoute, ComposerModelOption, SelectRouteModel } from './composerModelOptionTypes';
const NO_EXTRA_OPTIONS: readonly ComposerModelOption[] = [];
/** extraOptions are rows the host config defines outside provider inventory (route pools); they are choosable like any row. */
export function useComposerModelOptions(client: HostClient, topology: ProviderTopologyObservation, refreshTopology: () => Promise<unknown>, selectedChoice: RouteModelChoice | null, selectRouteModel: SelectRouteModel, activeConversationId: string | null, activeAgentId: string | null, allowPreference: boolean, extraOptions: readonly ComposerModelOption[] = NO_EXTRA_OPTIONS) {
    const [shortnames, setShortnames] = useState<ReadonlyMap<string, string>>(new Map());
    const [preference, setPreference] = useState<AgentModelPreference | null>(null);
    const [inventories, setInventories] = useState<ReadonlyMap<string, Inventory>>(new Map());
    const [listedScope, setListedScope] = useState('');
    const [loading, setLoading] = useState(false), [error, setError] = useState('');
    // A refused pick is kept apart from a failed listing: the pick is the person's and is shown; a listing is read again by itself.
    const [choiceError, setChoiceError] = useState('');
    const inventoryRef = useRef<ReadonlyMap<string, Inventory>>(new Map());
    const observer = useRef<ComposerModelObserver>();
    const observerClient = useRef<HostClient | null>(null);
    const refreshTopologyRef = useRef(refreshTopology), activeAgentIdRef = useRef(activeAgentId);
    refreshTopologyRef.current = refreshTopology;
    activeAgentIdRef.current = activeAgentId;
    const [pickerDebug, setPickerDebug] = useState(false);
    const lastPickerDigest = useRef('');
    const view = topology.view;
    const currentScope = view ? inventoryScope(view) : '';
    useEffect(() => { setError(''); setChoiceError(''); if (listedScope && currentScope && listedScope !== currentScope) void observer.current?.refresh(false); }, [activeConversationId, currentScope, listedScope]);
    useEffect(() => subscribeProviderModelInvalidation(() => { void observer.current?.refresh(false); }), [client]);
    useEffect(() => subscribeRouteModelInventory((reply) => {
        if (!view || listedScope !== currentScope)
            return;
        const route = view.routes.find((item) => item.route_instance_id === reply.route_instance_id);
        if (!route || !inventoryMatches(reply, route, view))
            return;
        setInventories((prior) => {
            const next = new Map(prior);
            next.set(route.route_instance_id, pushedInventory(prior.get(route.route_instance_id), reply, route, view));
            inventoryRef.current = next;
            observer.current?.accept(next);
            return next;
        });
    }), [currentScope, listedScope, view]);
    const options = useMemo(() => {
        if (!view)
            return [...extraOptions];
        const result: ComposerModelOption[] = [];
        for (const route of view.routes) {
            const account = view.accounts.find((item) => item.account_id === route.account_id);
            const shortname = shortnames.get(route.account_id) ?? account?.label ?? '';
            const candidate = inventories.get(route.route_instance_id);
            const inventory = candidate?.reply && !inventoryMatches(candidate.reply, route, view) ? undefined : candidate;
            const base = {
                accountId: route.account_id, shortname, routeId: route.route_instance_id, routeLabel: route.label
            };
            const cause = !account?.enabled || !route.enabled ? 'Account route is disabled.' : routeCause(route) ?? inventory?.unavailableReason ?? (inventory?.retry ? 'Refreshing models…' : !inventory ? 'Listing models…' : undefined);
            if (selectedChoice?.explicit_unverified && selectedChoice.route_instance_id === route.route_instance_id
                && !inventory?.reply?.inventory_observed
                && route.execution_modes.includes(selectedChoice.execution_mode)) {
                const manual = unverifiedRouteChoiceFor(selectedChoice.vendor_model_id, route, view, selectedChoice.execution_mode, inventory?.reply);
                if (manual && sameRouteModelSelection(manual, selectedChoice))
                    result.push({
                        ...base,
                        key: optionKey(manual), modelId: manual.vendor_model_id, label: manual.vendor_model_id,
                        mode: manual.execution_mode, routeModel: manual
                    });
            }
            if (cause && !inventory?.reply?.inventory_observed) {
                result.push({
                    ...base, key: `cause:${route.route_instance_id}`, modelId: '', label: cause,
                    unavailableReason: cause, modelNote: inventory?.reuseNote
                });
                continue;
            }
            const reply = inventory?.reply;
            if (!reply || !reply.inventory_observed)
                continue;
            if (reply.models.length === 0) {
                result.push({
                    ...base, key: `empty:${route.route_instance_id}`, modelId: '',
                    label: 'No models observed', unavailableReason: 'The current route inventory is empty.', modelNote: inventory?.reuseNote
                });
                continue;
            }
            const chat = reply.models.filter(isChatCapableModel);
            if (chat.length === 0) {
                result.push({
                    ...base, key: `notchat:${route.route_instance_id}`, modelId: '', label: 'No chat models on this route',
                    unavailableReason: `${reply.models.length === 1 ? 'The only listed model cannot' : `None of the ${reply.models.length} listed models can`} chat (see Admin › Providers).`,
                    modelNote: inventory?.reuseNote
                });
                continue;
            }
            if (route.execution_modes.length === 0) {
                result.push({
                    ...base, key: `mode:${route.route_instance_id}`, modelId: '',
                    label: 'No execution mode configured', unavailableReason: 'Choose a route mode in Admin.'
                });
                continue;
            }
            for (const model of chat)
                for (const mode of route.execution_modes) {
                    const observed = inventoryMatches(reply, route, view);
                    const option = composerModelOption(model, route, shortname, reply, mode);
                    if (!observed) {
                        const exact = unverifiedRouteChoiceFor(model.id, route, view, mode);
                        result.push({
                            ...option, routeModel: exact, unavailableReason: exact ? undefined : routeCause(route),
                            modelNote: [cause ?? 'Reading current route models…', inventory?.reuseNote].filter(Boolean).join(' '),
                            inventoryStatus: !cause || cause === 'Reading current route models…' || cause === 'Listing models…' ? 'reading' : 'unavailable'
                        });
                        continue;
                    }
                    result.push(cause ? {
                        ...option, modelNote: inventory?.retainedStatus === 'stale' ? `Using a stale model list. ${cause}` : cause
                    } : inventory?.reuseNote ? { ...option, modelNote: inventory.reuseNote } : option);
                }
        }
        result.push(...extraOptions);
        if (selectedChoice && !result.some((option) => option.routeModel && sameRouteModelSelection(option.routeModel, selectedChoice))) {
            const route = view.routes.find((candidate) => candidate.route_instance_id === selectedChoice.route_instance_id);
            const account = view.accounts.find((candidate) => candidate.account_id === selectedChoice.account_id);
            const selectedInventory = listedScope === currentScope ? inventories.get(selectedChoice.route_instance_id) : undefined;
            const routeReason = selectedInventory?.unavailableReason;
            const unavailableReason = !account ? MODEL_PROVIDER_REMOVED_NOTICE : !route ? MODEL_ROUTE_REMOVED_NOTICE
                : !account.enabled || !route.enabled ? MODEL_PROVIDER_DISABLED_NOTICE : undefined;
            const notChat = routeReason ? undefined
                : selectedInventory?.reply?.models.find((model) => model.id === selectedChoice.vendor_model_id && !isChatCapableModel(model));
            const reason = unavailableReason ?? routeReason ?? (notChat ? `The route lists this model as unable to chat (${composerModelNote(notChat.unavailable_reason)}).`
                : selectedInventory ? 'The selected model is absent from the current route inventory or its route changed.'
                : 'Reading the selected route’s current models.');
            result.push({
                key: `saved:${optionKey(selectedChoice)}`, accountId: selectedChoice.account_id,
                shortname: shortnames.get(selectedChoice.account_id) ?? account?.label ?? '',
                routeId: selectedChoice.route_instance_id, routeLabel: route?.label ?? '',
                modelId: selectedChoice.vendor_model_id, label: selectedChoice.vendor_model_id,
                mode: selectedChoice.execution_mode, routeModel: selectedChoice,
                inventoryStatus: !selectedInventory || selectedInventory.unavailableReason === 'Reading current route models…' ? 'reading'
                    : selectedInventory.unavailableReason ? 'unavailable' : 'absent',
                modelNote: unavailableReason ?? `${reason} ${notChat ? 'Choose a chat model.' : 'Send to see the current route result.'}`, unavailableReason
            });
        }
        return result;
    }, [currentScope, extraOptions, inventories, listedScope, selectedChoice, shortnames, topology.stale, view]);
    // One decision record per distinct option rebuild, only while ui.events debug is selected.
    useEffect(() => {
        if (!pickerDebug) {
            lastPickerDigest.current = '';
            return;
        }
        const events = composerPickerEvents(options, view, inventories, selectedChoice);
        const digest = JSON.stringify(events.map(event => event.fields));
        if (digest === lastPickerDigest.current)
            return;
        lastPickerDigest.current = digest;
        for (const event of events)
            void client.uiEvent(event).catch(() => undefined);
    }, [client, inventories, options, pickerDebug, selectedChoice, view]);
    const usageRouteChoice = useMemo(() => {
        if (!selectedChoice || selectedChoice.explicit_unverified || topology.stale || !view
            || listedScope !== currentScope || view.runtime_state !== 'active')
            return undefined;
        const route = view.routes.find((item) => item.route_instance_id === selectedChoice.route_instance_id
            && item.account_id === selectedChoice.account_id && item.route_type_id === selectedChoice.route_type_id
            && item.generation === selectedChoice.route_generation
            && item.credential_reference_id === selectedChoice.credential_reference_id
            && item.billing_lane_id === selectedChoice.billing_lane_id && item.enabled
            && item.execution_modes.includes(selectedChoice.execution_mode));
        const account = view.accounts.find((item) => item.account_id === selectedChoice.account_id && item.enabled);
        const inventory = route ? inventories.get(route.route_instance_id) : undefined;
        const reply = inventory?.reply;
        if (!route || !account || routeCause(route) || inventory?.retry || inventory?.unavailableReason
            || !reply?.inventory_observed || !inventoryMatches(reply, route, view)
            || reply.credential_generation !== selectedChoice.credential_generation
            || !reply.models.some((model) => model.id === selectedChoice.vendor_model_id))
            return undefined;
        return options.find((option) => option.routeModel && !option.routeModel.explicit_unverified
            && option.routeModel.account_id === selectedChoice.account_id
            && option.routeModel.route_instance_id === selectedChoice.route_instance_id
            && option.routeModel.route_type_id === selectedChoice.route_type_id
            && option.routeModel.route_generation === selectedChoice.route_generation
            && option.routeModel.credential_reference_id === selectedChoice.credential_reference_id
            && option.routeModel.credential_generation === selectedChoice.credential_generation
            && option.routeModel.billing_lane_id === selectedChoice.billing_lane_id
            && option.routeModel.vendor_model_id === selectedChoice.vendor_model_id
            && option.routeModel.execution_mode === selectedChoice.execution_mode
            && !option.unavailableReason)?.routeModel;
    }, [currentScope, inventories, listedScope, options, selectedChoice, topology.stale, view]);
    const manualRoutes = useMemo(() => {
        if (!view)
            return [] as ComposerManualRoute[];
        return view.routes.flatMap((route) => {
            const inventory = inventories.get(route.route_instance_id);
            const account = view.accounts.find((item) => item.account_id === route.account_id);
            const reply = inventory?.reply;
            if (!account?.enabled || !route.enabled
                || !route.execution_modes.length || !unverifiedRouteChoiceFor('probe', route, view, route.execution_modes[0], reply))
                return [];
            return [{
                    routeId: route.route_instance_id, shortname: shortnames.get(route.account_id) ?? account.label,
                    routeLabel: route.label, modes: route.execution_modes,
                    cause: reply?.inventory_observed ? inventory?.reuseNote ?? 'Enter a model ID directly'
                        : inventory?.unavailableReason ?? 'Enter a model ID directly'
                }];
        });
    }, [currentScope, inventories, listedScope, shortnames, topology.stale, view]);
    const preferred = useComposerAgentPreference(client, options, view, allowPreference ? preference : null, activeConversationId, activeAgentId, listedScope === currentScope && !loading, topology.stale, inventories);
    const load = useCallback(async () => { await observer.current?.refresh(true); }, []);
    useEffect(() => {
        if (!view)
            return;
        if (observer.current && observerClient.current === client)
            return;
        observer.current?.stop();
        const owner = new ComposerModelObserver(client, () => refreshTopologyRef.current(), inventoryRef.current, refreshed => {
            inventoryRef.current = refreshed.inventories;
            setInventories(refreshed.inventories);
            setListedScope(inventoryScope(refreshed.view));
            setShortnames(new Map(refreshed.config.accounts.map(account => [account.account_id, account.shortname])));
            const agent = refreshed.config.standing_agents.find(row => row.standing_agent_id === activeAgentIdRef.current && row.enabled);
            setPreference(agent?.model?.trim() ? {
                agentId: agent.standing_agent_id, modelId: agent.model.trim(), configRevision: refreshed.config.revision
            } : null);
            setPickerDebug(pickerDebugSelected(refreshed.config.debug_modules));
            setError('');
        }, cause => setError(failureText(cause)), setLoading);
        observer.current = owner;
        observerClient.current = client;
        owner.start();
    }, [client, view]);
    useEffect(() => () => { observer.current?.stop(); observer.current = undefined; observerClient.current = null; }, []);
    // The model list, shortnames, agent model preference and picker debug flag are read from the config; a revision applied elsewhere re-reads them.
    useEffect(() => createPushedReadController(client, 'config', async () => { await observer.current?.refresh(false); }, { minGapMs: 1000, initialRead: false }).dispose, [client]);
    // This only changes how an old configuration error is displayed. Composer
    // does not use it to disable Send; the host owns admission and provenance.
    const selectedReady = preferred.choice !== null || (!topology.stale && selectedChoice !== null && options.some((option) => !option.key.startsWith('saved:') && option.routeModel
        && sameRouteModel(option.routeModel, selectedChoice)
        && option.routeModel.observation_id === selectedChoice.observation_id && !option.unavailableReason));
    const inventoryNotice = view?.routes.flatMap((route) => {
        // A valid retained list (same route, generation and credential) is normal and stays quiet;
        // only a list that failed to match or read explains itself in the chat.
        const inventory = inventories.get(route.route_instance_id);
        const note = inventory?.retry ? inventory.reuseNote : undefined;
        return note ? [`${route.label}: ${note}`] : [];
    }).join(' ') ?? '';
    const failedRoutes = view?.routes.filter((route) => inventories.get(route.route_instance_id)?.retry).map((route) => route.label) ?? [];
    const inventoryRefreshNotice = !view || loading ? '' : listedScope !== currentScope
        ? 'Provider routes changed since this model list was read.'
        : failedRoutes.length ? `${failedRoutes.join(', ')} model list could not be read.` : '';
    // Every pick either reaches the host or leaves its cause in the chat notice; none is dropped silently.
    const commit = useCallback((choice: RouteModelChoice) => {
        setChoiceError('');
        void selectRouteModel(choice).then((refusal) => { if (refusal) setChoiceError(refusal); });
    }, [selectRouteModel]);
    const choose = useCallback((key: string) => {
        const option = options.find((item) => item.key === key);
        const refuse = (text: string, cause: string) => { setChoiceError(text); void client.uiEvent(pickerRefusalEvent(activeConversationId, key, cause, options.length)).catch(() => undefined); };
        if (!option) refuse('That choice is no longer listed. Choose again.', 'option_not_listed');
        else if (!activateComposerModelOption(option, commit)) refuse(`${option.label}: ${option.unavailableReason ?? 'this choice cannot be used.'}`, 'option_unavailable');
    }, [activeConversationId, client, commit, options]);
    const chooseManual = useCallback((routeId: string, modelId: string, mode: 'ordinary' | 'native_agent'): boolean => {
        const route = view?.routes.find((item) => item.route_instance_id === routeId);
        const reply = inventories.get(routeId)?.reply;
        const id = modelId.trim();
        if (!route || !view || !route.execution_modes.includes(mode)
            || id.length === 0 || id.length > 1024 || /[\u0000-\u001f]/.test(id)) {
            setChoiceError('Enter a valid model ID for the selected route.');
            return false;
        }
        const choice = unverifiedRouteChoiceFor(id, route, view, mode, reply);
        if (!choice || !manualRoutes.some((item) => item.routeId === routeId)) {
            setChoiceError(route ? routeCause(route) ?? 'Current route details are being observed.' : 'The selected route is no longer configured.');
            return false;
        }
        commit(choice);
        return true;
    }, [commit, currentScope, inventories, listedScope, manualRoutes, view]);
    return {
        options, manualRoutes, load, choose, chooseManual, loading, busy: loading, error, choiceError, selectedReady,
        inventoryNotice, inventoryRefreshNotice,
        debug: pickerDebug, preferredChoice: preferred.choice, preferenceReason: preferred.reason, usageRouteChoice
    };
}
