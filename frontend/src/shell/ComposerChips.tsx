import { usePickerMenuDiagnostics } from './composerPickerMenuDiagnostics';
import { CodedMessage } from './CodedMessage';
import { ChipChevron } from './ChipChevron';
import type { ComposerBinding } from './composerTypes';
import type { ComposerModelOption } from './useComposerModelOptions';
import { canSelectComposerModel } from './composerModelOption';
import { sameRouteModelSelection, type RouteModelChoice } from './routeModelChoice';
import './ComposerBindingDetails.css';
import './ComposerModelChoice.css';
import { useEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from 'react';
import { effortLevelLabel, type EffortChoice } from '../bridge/modelCapabilities';
import { ModelPickerList } from './ModelPickerList';
import { ModelPickerControls } from './ModelPickerControls';
import { arrangeModels, DEFAULT_PICKER_FILTERS, isAutoPickerKey, type PickerFilters } from './modelPickerOrder';
import type { ModelPickerPrefsController } from './useModelPickerPrefs';

/** No host connected: nothing is pinned or recent and nothing can be saved. */
const NO_PICKER_PREFS: ModelPickerPrefsController = { pins: new Set(), recents: new Map(), error: '', pin: () => undefined, use: () => undefined };
import { ComposerModelMenuFocus } from './composerModelMenuFocus';
import { NO_EFFORT_VALUE } from './composerChipState';
import { menuAboveField } from './menuAboveField';
import { inputMethodOwnsKey } from '../primitives/keyboard/inputMethodKey';

/** Composer.tsx's chip row: Model, Effort and Access. Split out to keep Composer.tsx under the file-size line. */

export interface ComposerChip { readonly label: string; readonly elevated?: boolean; }

function hasChipValue(label: string): boolean {
  const trimmed = label.trim();
  return trimmed !== '' && trimmed !== '—' && trimmed !== 'unavailable';
}

/** Rows rendered per page of the picker; larger catalogs grow by this on Show more. */
const MODEL_PAGE = 80;
const effortLabel = (option: EffortChoice): string => option.label ?? effortLevelLabel(option.value);
/** Short chip words for a saved model its provider no longer lists (a choice for the person).
 * Whether the list has been read yet is the host's bookkeeping and has no words. */
function inventoryMark(status: ComposerModelOption['inventoryStatus'] | 'unchecked'): string | undefined {
  return status === 'absent' ? 'not in current model list' : undefined;
}

/** Read-only status chip (currently only the Model fallback when no bindings are published). */
export function ComposerChipView({
  name,
  label,
  elevated = false,
  showActivity = false,
}: ComposerChip & { readonly name: string; readonly showActivity?: boolean }) {
  const hasValue = hasChipValue(label);
  // No value draws no chip.
  if (!hasValue) return null;
  const displayLabel = label.trim();
  const className = [
    'gormlinComposer__chip',
    `gormlinComposer__chip--${name.toLowerCase()}`,
    elevated ? 'gormlinComposer__chip--elevated' : undefined,
    hasValue ? undefined : 'gormlinComposer__chip--empty',
  ].filter(Boolean).join(' ');

  return (
    <span className={className} role="status" aria-label={hasValue ? `${name}: ${displayLabel}` : `${name} unavailable`}>
      {showActivity && hasValue ? <span className="gormlinComposer__chipDot" aria-hidden="true" /> : null}
      <span className="gormlinComposer__chipLabel" aria-hidden="true">{displayLabel}</span>
    </span>
  );
}

/** Keyboard-activatable chat override menu; empty inherits the elected agent then Admin preference. */
export function EffortChipSelect({ level, effective, source, options, disabled, errorId, onChange }: {
  readonly level: string;
  readonly effective: string | null;
  readonly source: 'chat' | 'agent' | 'admin' | 'model' | 'fallback';
  readonly options: readonly EffortChoice[];
  readonly disabled: boolean;
  readonly errorId?: string;
  readonly onChange?: (level: string) => void;
}) {
  const hasLevel = options.some((option) => option.value === level);
  const sourceLabel = source === 'chat' ? 'chat override' : source === 'agent' ? 'agent default' : source === 'model' ? 'model default' : source === 'fallback' ? 'model fallback' : 'Admin default';
  const effectiveOption = options.find((option) => option.value === effective);
  const disabledReason = options.length === 1 ? options[0].disabledReason : undefined;
  const disabledLabel = disabledReason ? effortLabel(options[0]) : undefined;
  const effectiveLabel = effectiveOption ? effortLabel(effectiveOption) : effective === null || effective === '' ? 'not reported' : effortLevelLabel(effective);
  const kindLabel = options[0]?.value === NO_EFFORT_VALUE ? 'Effort' : 'Thinking';
  const note = (effectiveOption ?? options[0])?.note;
  const noteText = note ? ` ${note}` : '';
  return (
    <label
      className={`gormlinComposer__chip gormlinComposer__chip--effort gormlinComposer__effortChip${hasLevel ? '' : ' gormlinComposer__chip--empty'}`}
      title={disabledReason ? `${disabledLabel}: ${disabledReason}` : `${effectiveLabel}, from ${sourceLabel}.${noteText}`}
      aria-disabled={disabledReason ? true : undefined}
      aria-label={disabledReason ? `${kindLabel}: ${disabledLabel}. ${disabledReason}` : `Effective effort: ${effectiveLabel}, from ${sourceLabel}. ${hasLevel ? `Selection: ${effortLabel(options.find((option) => option.value === level)!)}` : 'Selection unavailable'}.${noteText}`}
    >
      <select
        className="gormlinComposer__effortChipSelect gormlin-focus-ring"
        aria-label={disabledReason ? `${kindLabel}: ${disabledLabel}. ${disabledReason}` : `Chat effort override. Effective effort is ${effectiveLabel}, from ${sourceLabel}.${noteText}`}
        aria-describedby={errorId}
        data-effort-value={hasLevel ? level : ''}
        value={hasLevel ? level : ''}
        disabled={disabled || options.length === 0 || disabledReason !== undefined}
        onChange={(event) => onChange?.(event.target.value)}
      >
        {hasLevel ? null : <option value="">Unavailable</option>}
        {options.map((option) => <option key={option.value} value={option.value}>{option.value === NO_EFFORT_VALUE && !option.label ? 'No effort' : effortLabel(option)}</option>)}
      </select>
      <ChipChevron />
    </label>
  );
}

export function BindingChipSelect({ bindings, options = [], selectedRouteModel, preferredSelection = false, preferenceReason = '', disabled, loading = false, onFocus, openRequest = 0, onChange, onSetDefault, onOpenAdmin, onSetUpAuto, prefs: hostPrefs }: {
  readonly bindings: readonly ComposerBinding[];
  readonly options?: readonly ComposerModelOption[];
  readonly selectedRouteModel?: RouteModelChoice | null;
  readonly preferredSelection?: boolean;
  readonly preferenceReason?: string;
  readonly disabled: boolean;
  readonly loading?: boolean;
  readonly onFocus?: () => void;
  /** A new value opens the menu, as pressing the chip does. */
  readonly openRequest?: number;
  readonly onChange?: (optionKey: string) => void;
  readonly onSetDefault?: () => void;
  readonly onOpenAdmin?: () => void;
  /** Present only while an account could run Auto and its decision model is missing: opens Auto's setup in Admin. */
  readonly onSetUpAuto?: () => void;
  /** Host-held pins and recents; absent only where no host is connected. */
  readonly prefs?: ModelPickerPrefsController;
}) {
  const selectedOption = options.find((option) => selectedRouteModel && option.routeModel
    && sameRouteModelSelection(option.routeModel, selectedRouteModel)) ?? options.find((option) => selectedRouteModel && !option.routeModel
      && option.accountId === selectedRouteModel.account_id && option.routeId === selectedRouteModel.route_instance_id
      && option.modelId === selectedRouteModel.vendor_model_id && option.mode === selectedRouteModel.execution_mode);
  const model = selectedRouteModel?.vendor_model_id || (selectedRouteModel?.pool_id ? selectedOption?.label ?? 'Route pool' : 'Choose model');
  const modelLabel = selectedOption?.label || model;
  const account = selectedRouteModel ? selectedOption?.shortname ?? selectedRouteModel.account_id : undefined;
  // Inventory is advisory (contract v2): Send still sends this exact model.
  // The chip says when the current route listing does not confirm it.
  const inventory = selectedRouteModel && !selectedRouteModel.explicit_unverified
    ? selectedOption?.unavailableReason?.startsWith('Model unavailable:') ? selectedOption.unavailableReason
      : inventoryMark(selectedOption?.inventoryStatus ?? (selectedOption ? undefined : loading ? 'reading' : 'unchecked')) : undefined;
  const inventoryNote = inventory ? selectedOption?.modelNote ?? '' : undefined;
  const [open, setOpen] = useState(false);
  const [visibleCount, setVisibleCount] = useState(MODEL_PAGE);
  const [query, setQuery] = useState('');
  const [filters, setFilters] = useState<PickerFilters>(DEFAULT_PICKER_FILTERS);
  const prefs = hostPrefs ?? NO_PICKER_PREFS;
  const searchRef = useRef<HTMLInputElement | null>(null);
  const searchOnOpen = useRef(true);
  const [focusRequest, setFocusRequest] = useState(0);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const restoringFocus = useRef(false);
  // The button outside this chip that opened the menu (openRequest), while it is open.
  const openedBy = useRef<HTMLElement | null>(null);
  const optionRefs = useRef(new Map<string, HTMLButtonElement>());
  const menuFocus = useRef(new ComposerModelMenuFocus());
  const selectedKey = selectedOption?.key;
  // The menu lists what can be picked now. A route with nothing to pick, a model its route cannot run and an Auto that
  // cannot run are not rows. The chat's current choice stays listed when it has stopped being pickable, so it is still named.
  const choices = useMemo(() => options.filter((option) => canSelectComposerModel(option) || option.key === selectedKey), [options, selectedKey]);
  const arranged = useMemo(() => arrangeModels(choices, { pins: prefs.pins, recents: prefs.recents, filters, query }), [choices, prefs.pins, prefs.recents, filters, query]);
  const shown = useMemo(() => arranged.entries.slice(0, visibleCount), [arranged, visibleCount]);
  usePickerMenuDiagnostics(open, choices.length, arranged, shown, selectedKey, filters, query);
  // The menu is empty when no provider model or pool is listed (an Auto row alone means its models are still being read).
  const noModels = choices.every((option) => isAutoPickerKey(option.key));
  const navigableChoices = useMemo(() => shown.map((entry) => entry.model), [shown]);
  const requestOptionFocus = (key: string | undefined) => { menuFocus.current.request(key ?? ''); setFocusRequest((value) => value + 1); };
  const begin = (edge: 'first' | 'last' | 'selected' = 'selected') => {
    // Opening from the chip focuses the search box (see the effect below); End/ArrowUp land on the last row.
    searchOnOpen.current = edge === 'selected';
    if (edge !== 'selected') requestOptionFocus(edge === 'last' ? navigableChoices[navigableChoices.length - 1]?.key : navigableChoices[0]?.key);
    setOpen(true);
  };
  const close = (returnFocus = false) => {
    menuFocus.current.cancel();
    setOpen(false);
    if (returnFocus) { restoringFocus.current = true; triggerRef.current?.focus(); }
  };
  // Escape gives the focus back to the button that opened the menu; after a choice that button may be gone, so close(true) uses the chip.
  const dismiss = () => {
    const opener = openedBy.current;
    if (!opener?.isConnected) { close(true); return; }
    close(); opener.focus();
  };
  useEffect(() => {
    if (!open) { menuFocus.current.cancel(); openedBy.current = null; return; }
    menuFocus.current.flush(navigableChoices[0]?.key, (key) => optionRefs.current.get(key));
  }, [focusRequest, navigableChoices, open]);
  const wasOpen = useRef(false);
  useEffect(() => {
    if (open && !wasOpen.current) { setQuery(''); setVisibleCount(MODEL_PAGE); if (searchOnOpen.current) searchRef.current?.focus(); }
    wasOpen.current = open;
  }, [open]);
  const openedFor = useRef(openRequest);
  useEffect(() => {
    if (openedFor.current === openRequest) return;
    openedFor.current = openRequest;
    openedBy.current = document.activeElement instanceof HTMLElement && document.activeElement !== document.body ? document.activeElement : null;
    triggerRef.current?.focus(); begin();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [openRequest]);
  const move = (key: string, delta: number) => {
    const index = navigableChoices.findIndex((option) => option.key === key);
    const next = navigableChoices[(index + delta + navigableChoices.length) % navigableChoices.length];
    if (next) requestOptionFocus(next.key);
  };
  const optionKeyDown = (event: ReactKeyboardEvent<HTMLButtonElement>, option: ComposerModelOption) => {
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') { event.preventDefault(); move(option.key, event.key === 'ArrowDown' ? 1 : -1); }
    else if (event.key === 'Home' || event.key === 'End') { event.preventDefault(); begin(event.key === 'Home' ? 'first' : 'last'); }
  };
  return (
    <div className="gormlinComposer__chip gormlinComposer__chip--model gormlinComposer__bindingChip" onBlur={(event) => {
      if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setOpen(false);
    }}>
      <span className="gormlinComposer__chipDot" aria-hidden="true" />
      <button ref={triggerRef} type="button" className="gormlinComposer__bindingChipSelect gormlin-focus-ring"
        aria-label={`${selectedRouteModel ? 'Selected model for next message' : 'Message model'}: ${account ? `${account} · ` : ''}${modelLabel}${modelLabel !== model ? `, model ID ${model}` : ''}${selectedOption?.routeLabel ? `, route ${selectedOption.routeLabel}` : ''}${inventory ? `, ${inventory}. ${inventoryNote}` : ''}`}
        title={`${account ? `${account} · ` : ''}${modelLabel}${modelLabel !== model ? ` (${model})` : ''}${inventory ? `\n${inventory}: ${inventoryNote}` : ''}`}
        aria-expanded={open} disabled={disabled} onFocus={() => {
          if (restoringFocus.current) restoringFocus.current = false; else onFocus?.();
        }}
        onClick={() => open ? close() : begin()} onKeyDown={(event) => {
          if (event.key === 'ArrowDown' || event.key === 'Enter' || event.key === ' ') { event.preventDefault(); begin('selected'); }
          else if (event.key === 'ArrowUp') { event.preventDefault(); begin('last'); }
        }}>
        <span className="gormlinComposer__bindingChipText">{account && <><span className="gormlinComposer__modelPrefix">{account} ·&nbsp;</span><wbr /></>}<span className="gormlinComposer__modelChoiceName">{modelLabel}</span>{inventory && <span className="gormlinComposer__inventoryMark" data-inventory-status={selectedOption?.inventoryStatus ?? 'unchecked'}> · {inventory}</span>}{preferredSelection && <small className="gormlinComposer__bindingChipContext">Preferred{selectedOption?.routeLabel ? ` · ${selectedOption.routeLabel}` : ''}</small>}</span>
        <ChipChevron />
      </button>
      {open && <div className="gormlinComposer__modelMenu" style={menuAboveField(triggerRef.current)} onKeyDown={(event) => {
        if (event.key === 'Escape' && !inputMethodOwnsKey(event, 'model_search', 'chat')) { event.preventDefault(); dismiss(); }
      }}>
        <ModelPickerControls query={query} onQuery={(value) => { setQuery(value); setVisibleCount(MODEL_PAGE); }} filters={filters}
          onFilters={(next) => { setFilters(next); setVisibleCount(MODEL_PAGE); }} hidden={arranged.hiddenByFilters} searchRef={searchRef}
          onSearchKeyDown={(event) => {
            if (inputMethodOwnsKey(event, 'model_search', 'chat')) return; // composing: Down and Esc are the input method's
            if (event.key === 'ArrowDown') { event.preventDefault(); requestOptionFocus(navigableChoices[0]?.key); }
          }} />
        {preferenceReason && <p className="gormlinComposer__modelEmpty" role="status">{preferenceReason}</p>}
        {prefs.error && <p className="gormlinComposer__modelEmpty" role="alert"><CodedMessage text={prefs.error} /></p>}
        <ModelPickerList entries={shown} selectedKey={selectedKey} pins={prefs.pins} optionRefs={optionRefs}
          onNavigate={optionKeyDown} onTogglePin={prefs.pin}
          onSelect={(choice, key) => {
            // Recents name a provider account's model (the host checks the account); a pool has none and keeps its own group.
            if (!choice.pool_id) prefs.use(choice.account_id, choice.vendor_model_id);
            onChange?.(key); close(true);
          }} />
        {arranged.entries.length > shown.length && <button type="button" className="gormlinComposer__modelAdmin target-size"
          onClick={() => setVisibleCount((value) => value + MODEL_PAGE)}>Show more models ({arranged.entries.length - shown.length})</button>}
        {((onSetDefault && selectedRouteModel) || onSetUpAuto) && <div className="gormlinComposer__modelFooter">
          {onSetUpAuto && <button type="button" className="gormlinComposer__modelDefault target-size gormlin-focus-ring"
            title="Auto picks a model for each message. It needs one download first." onClick={() => { close(); onSetUpAuto(); }}>Set up Auto</button>}
          {onSetDefault && selectedRouteModel && <button type="button" className="gormlinComposer__modelDefault target-size gormlin-focus-ring"
            onClick={() => { onSetDefault(); close(true); }}>Use as default for new chats</button>}</div>}
        {/* Typed model IDs are not offered (AMENDMENTS: Model picker, L09). */}
        {noModels && <div className="gormlinComposer__modelEmpty" role="status">{loading ? 'Looking for models…' : 'No models yet.'}</div>}
        {onOpenAdmin && noModels && !loading && <button type="button" className="gormlinComposer__modelAdmin target-size" onClick={onOpenAdmin}>Set up a provider in Admin</button>}
      </div>}
    </div>
  );
}

export function BindingDetails({ binding }: { readonly binding: ComposerBinding | undefined }) {
  if (binding === undefined) {
    return <p className="gormlinComposer__bindingNotice" role="status">The selected binding is no longer published by the host.</p>;
  }
  return (
    <details className="gormlinComposer__bindingDetails" role="group">
      <summary className="target-size">Binding details</summary>
      <p>Model <code>{binding.vendor_model_id ?? 'unavailable'}</code> · Mode <code>{binding.execution_mode}</code> · Account {binding.account_label || binding.account_id}{binding.billing_lane_id ? ` · Payer ${binding.billing_lane_label || binding.billing_lane_id}` : ''}{binding.route_label ? ` · Route ${binding.route_label}` : ''}</p>
    </details>
  );
}
