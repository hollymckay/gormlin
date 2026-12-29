import { type FocusEvent, type FormEvent, type KeyboardEvent as ReactKeyboardEvent, type ReactElement, useEffect, useId, useMemo, useRef, useState } from 'react';
import type { BrowserControlAction, BrowserControlOptions } from './browserSchemas';
import { BrowserOneFieldSuggestions, navigateURL, nextIntent, searchURL, type BrowserIntent, type BrowserOneFieldSuggestion } from './BrowserOneField';
import { BrowserTrail } from './BrowserTrail';
import { BrowserAnswerPage } from './BrowserAnswerPage';
import { BrowserBookmarks } from './BrowserBookmarks';
import { BrowserZoomBadge } from './BrowserZoomBadge';
import { BrowserFindBar } from './BrowserFindBar';
import { BrowserPageAccess } from './BrowserPageAccess';
import { BrowserTabMenu } from './BrowserTabMenu';
import { useBrowserPanels, usePageActivated } from './useBrowserPanels';
import { useBrowserShortcutReceipts, useBrowserShortcuts } from './useBrowserShortcuts';
import { Tabs } from '../primitives/tabs';
import { AnswerIcon, ArrowRightIcon, LockIcon, SendIcon } from './browserChromeIcons';
import { promptFor, questionFor } from './browserChromePrompt';
import { barHint } from './browserChromeHint';
import { BrowserNavButtons } from './BrowserNavButtons';
import { useBrowserShortcutFocus } from './useBrowserShortcutFocus';
import { useBrowserChromeKeys } from './useBrowserChromeKeys';
import { buildTabItems } from './browserTabItems';
import { BrowserNewTabButtons } from './BrowserNewTabButtons';
import { BrowserSecureBadge } from './BrowserSecureStatusLine';
import { BrowserPersistenceStatus } from './BrowserPersistenceStatus';
import { reportFocusAfterSubmit } from './browserFocusReceipt';
import { inputMethodOwnsKey } from '../primitives/keyboard/inputMethodKey';
import { oneFieldVerdict } from './browserOneFieldVerdict';
import { isStopLoadingCommand, runBrowserCommand } from './browserCommands';
import { BrowserToolbarActions } from './BrowserToolbarActions';
import { askablePage } from './browserAskText';
import { SECURE_TEXT_ATTRIBUTE } from './browserSecureText';
import { useBrowserTabAnnouncements } from './useBrowserTabAnnouncements';
import type { BrowserAskTarget } from './useBrowserAnswer';
import type { BrowserChromeProps } from './BrowserChromeProps';
import './BrowserChrome.css';
export type { BrowserChromeProps };

function isHTTPS(url?: string): boolean { return url?.startsWith('https://') === true; }
function isStopLoadingSuggestion(suggestion: BrowserOneFieldSuggestion): boolean {
  return suggestion.kind === 'command' && isStopLoadingCommand(suggestion.value);
}
// The person's toolbar acts even while an agent drives (gormlin:189); only a closing or detached browser holds it back.
const BROWSER_CLOSING = 'The browser is closing.';

export function BrowserChrome({
  state, draft, onDraftChange, onEditingChange, onSubmit, onAction, navigationDisabled, dismissDisabled, navigationBusy, busyActions, onAsk,
  askTargets = [], askTargetId = null, answer, agentLabel, reviewAuthorAgentId, trailCollapsed, trailWidth, trailMaxWidth, onToggleTrail, onTrailWidthChange,
  onTrailWidthCommit, searchURLPrefix,
}: BrowserChromeProps): ReactElement {
  const [modeOverride, setModeOverride] = useState<BrowserIntent | null>(null);
  const [editing, setEditing] = useState(false);
  const [highlightedSuggestionId, setHighlightedSuggestionId] = useState<string | null>(null);
  const [notice, setNotice] = useState('');
  const panels = useBrowserPanels();
  const [findTabs, setFindTabs] = useState<readonly string[]>([]); // the tabs whose find bar is open
  const lastFind = useRef('');
  const [findFocus, setFindFocus] = useState(0);
  const [tabMenu, setTabMenu] = useState<{ readonly x: number; readonly y: number; readonly tabId: string } | null>(null);
  const listboxId = useId();
  const sendRef = useRef<HTMLButtonElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const retryFocus = useRef(false);
  const popupRef = useRef<HTMLDivElement>(null);
  const toolbarRef = useRef<HTMLFormElement>(null);
  const targetPresent = state.target_id !== null && state.generation !== null;
  const targetControlsDisabled = navigationDisabled || !state.attached || !targetPresent;
  const blockedNotice = navigationDisabled ? BROWSER_CLOSING : `Browser is not attached${state.reason ? `: ${state.reason}` : ''}.`;
  const answerSelected = answer !== null && answer !== undefined && answer.activeAnswerId !== null;
  const nativeLoading = !answerSelected && state.loading;
  const lifecycle: BrowserControlAction = nativeLoading ? 'stop' : 'reload';
  const answerConversation = answerSelected ? answer.conversationId : '', answerPage = answerSelected ? answer.observedURL : '';
  const verdict = useMemo(() => oneFieldVerdict({ draft, modeOverride, state, askTargets, askTargetId, askEnabled: onAsk !== undefined,
    answer: answerSelected ? { conversationId: answerConversation, observedURL: answerPage } : null, searchURLPrefix, nativeLoading, highlightedSuggestionId, reviewAuthorAgentId }),
  [answerConversation, answerPage, answerSelected, askTargetId, askTargets, draft, highlightedSuggestionId, modeOverride, nativeLoading, onAsk, reviewAuthorAgentId, searchURLPrefix, state]);
  const { typed, explicitCommand, explicitSearch, observedURL, activeTarget, defaultAskTarget, mode, matchingTargets, suggestions, suggestionIndex, selectedSuggestion, selectedTarget } = verdict;
  const submittingStop = selectedSuggestion ? isStopLoadingSuggestion(selectedSuggestion) : mode === 'command' && isStopLoadingCommand(explicitCommand);
  const answerResting = answerSelected && !editing;
  const answerFieldValue = answerResting ? answer.prompt || answer.observedURL : draft;
  const markEditing = (value: boolean): void => { setEditing(value); if (!value) setModeOverride(null); onEditingChange?.(value); };
  usePageActivated(() => { if (editing) { markEditing(false); inputRef.current?.blur(); } }); // the page took the keyboard: the field and its list let go
  useBrowserTabAnnouncements(state, answer?.tabs ?? []);
  const beginInputEditing = (): void => {
    if (answerResting) onDraftChange('');
    markEditing(true);
  };
  const selectAddress = (input: HTMLInputElement): void => {
    const value = input.value;
    input.select();
    // Focus and the suggestion popup can re-render the controlled input after
    // this click. Restore selection after that render unless typing began.
    requestAnimationFrame(() => {
      if (document.activeElement === input && input.value === value) input.select();
    });
  };
  const clearSelectedAnswer = (): void => { if (answerSelected) answer?.onSelectAnswer(''); };
  // Leaving an answer shows the page it was asked about (its tab, or that page in a new tab); the page's own history never moves.
  const leaveAnswer = (): void => { answer?.onBackToPage(); };
  const dispatchNavigation = (action: BrowserControlAction, url?: string, options?: BrowserControlOptions): void => {
    if (action === 'stop') { onAction(action); return; }
    if (action === 'back' && answerSelected) { leaveAnswer(); return; }
    const recoverTab = action === 'switch_tab' && !navigationDisabled && targetPresent && state.tabs.some((tab) => tab.id === options?.tab_id);
    // A new tab needs no page; every other control acts on the page showing.
    const disabled = action === 'new_tab' || action === 'new_secure_tab' ? navigationDisabled : targetControlsDisabled;
    if (disabled && !recoverTab) {
      setNotice(blockedNotice);
      return;
    }
    clearSelectedAnswer(); onAction(action, url, options);
    if (action === 'navigate') releaseToPage();
  };
  const handleFocusBoundaryBlur = (event: FocusEvent<HTMLElement>): void => {
    const next = event.relatedTarget;
    if (next instanceof Node && (toolbarRef.current?.contains(next) || popupRef.current?.contains(next))) return;
    markEditing(false);
  };
  const runCommand = (value: string): boolean => runBrowserCommand(value, state, dispatchNavigation, (action, url, options) => {
    if (action === 'stop' || !targetControlsDisabled) onAction(action, url, options);
    else setNotice(blockedNotice);
  });
  // About the page: the question (or a summary request) with its address. Pageless: the typed question alone.
  const ask = (target: BrowserAskTarget, pageless: boolean): void => {
    if (targetControlsDisabled) { setNotice(blockedNotice); return; }
    const page = pageless ? '' : askablePage(observedURL);
    const prompt = pageless ? questionFor(typed, target) : promptFor(typed, target);
    if (!onAsk) { setNotice('There is no agent to ask.'); return; }
    if (prompt === '' || (!pageless && page === '')) { setNotice('Type a question to ask.'); return; }
    onAsk(prompt, page, target.conversationId);
  };
  const toolbarLabel = answerResting ? 'Answer' : verdict.verdictLabel;
  const hint = barHint({ editing, agentLabel: selectedTarget?.label, url: state.url, answerCreatedAt: answerSelected ? answer?.createdAt : undefined });
  const historyNotice = Boolean(state.history_status?.read_error || state.history_status?.write_error || state.history_status?.truncated || state.history_status?.loading || state.history_error || busyActions.has('retry_history'));
  const suggestionOpen = editing && ((typed !== '' || mode === 'command') && suggestions.length > 0 || historyNotice);
  useEffect(() => {
    if (!retryFocus.current || busyActions.has('retry_history')) return;
    retryFocus.current = false;
    if (document.activeElement === document.body || document.activeElement?.closest('.browser-one-field__retry')) inputRef.current?.focus();
  }, [busyActions, state.history_status?.revision]);
  useBrowserShortcutFocus(state, draft, inputRef, onDraftChange, markEditing);
  useBrowserChromeKeys({ state, answer, answerSelected, navigationDisabled, targetControlsDisabled, inputRef, onAction, onDraftChange, beginInputEditing, markEditing });
  const findTab = state.active_tab_id ?? '';
  const panelHandlers = { openFind: () => { setFindTabs((open) => [...open.filter((id) => id !== findTab), findTab]); setFindFocus((n) => n + 1); }, openDownloads: () => panels.show('downloads'), openBookmarks: () => panels.show('bookmarks'), showHistory: () => { if (trailCollapsed) onToggleTrail(); } };
  // The Back key on an answer leaves the answer, as the Back button does.
  useBrowserShortcuts({ state, navigationDisabled, targetControlsDisabled, onAction: (action, url, options) => (action === 'back' && answerSelected ? leaveAnswer() : onAction(action, url, options)), ...panelHandlers });
  useBrowserShortcutReceipts(state, panelHandlers);
  const closeFindBar = (): void => setFindTabs((open) => open.filter((id) => id !== findTab));
  const closeFind = (): void => { closeFindBar(); onAction('stop_find'); };
  useEffect(closeFindBar, [state.observation?.document_revision]); // eslint-disable-line react-hooks/exhaustive-deps -- another page, not another tab
  useEffect(() => { setTabMenu(null); setModeOverride(null); panels.hide('extensions'); }, [state.active_tab_id, state.observation?.document_revision]);
  const moveSuggestion = (direction: 1 | -1): void => {
    const enabled = suggestions.map((suggestion, index) => suggestion.disabled ? -1 : index).filter((index) => index >= 0);
    if (enabled.length === 0) return;
    const position = enabled.indexOf(suggestionIndex);
    const next = enabled[(position + direction + enabled.length) % enabled.length];
    setHighlightedSuggestionId(suggestions[next].id);
  };
  // Like a browser, a submitted address leaves the address bar and its Send button: DOM focus is released here and
  // the host moves keyboard focus to the page view once the navigation is issued.
  const releaseToPage = (): void => {
    const held = document.activeElement;
    if (held instanceof HTMLElement && toolbarRef.current?.contains(held)) held.blur();
  };
  const activate = (suggestion: BrowserOneFieldSuggestion): void => {
    if (suggestion.disabled) { setNotice(suggestion.detail); return; }
    if (navigationDisabled && !isStopLoadingSuggestion(suggestion)) { setNotice(BROWSER_CLOSING); return; }
    markEditing(false); setHighlightedSuggestionId(null); releaseToPage();
    if (suggestion.kind === 'command') { if (!runCommand(suggestion.value ?? '')) setNotice('That browser command is unavailable.'); return; }
    if (suggestion.kind === 'tab' && suggestion.tabId) { dispatchNavigation('switch_tab', undefined, { tab_id: suggestion.tabId }); return; }
    if (suggestion.kind === 'ask') { const target = askTargets.find((candidate) => candidate.conversationId === suggestion.value); if (target) ask(target, suggestion.pageless === true); else setNotice('There is no agent to ask.'); return; }
    if (suggestion.kind === 'search') { const url = searchURL(suggestion.value ?? '', searchURLPrefix); if (url) dispatchNavigation('navigate', url); return; }
    if (suggestion.kind === 'navigate' || suggestion.kind === 'history' || suggestion.kind === 'bookmark') { dispatchNavigation('navigate', suggestion.value); return; }
    setNotice('There is no agent to ask.');
  };
  const submit = (event: FormEvent<HTMLFormElement>): void => { runSubmit(event); reportFocusAfterSubmit(mode); };
  const runSubmit = (event: FormEvent<HTMLFormElement>): void => {
    event.preventDefault();
    if (answerResting) { beginInputEditing(); return; }
    if (navigationDisabled && !submittingStop) { setNotice(BROWSER_CLOSING); return; }
    if (selectedSuggestion) { activate(selectedSuggestion); return; }
    if (mode === 'ask' && typed !== '') { const target = typed.startsWith('@') ? (matchingTargets.length === 1 ? matchingTargets[0] : undefined) : defaultAskTarget; if (target) ask(target, askablePage(observedURL) === ''); else setNotice('Choose one agent with @ before asking.'); markEditing(false); return; }
    if (mode === 'command' || typed.startsWith('>')) { if (!runCommand(explicitCommand)) setNotice('That browser command is unavailable.'); markEditing(false); return; }
    if (typed !== '') { const url = typed.startsWith('/') ? searchURL(explicitSearch, searchURLPrefix) : navigateURL(typed, searchURLPrefix); if (url) dispatchNavigation('navigate', url); markEditing(false); return; }
    onSubmit(event); markEditing(false);
  };
  const followUp = (): void => {
    onDraftChange(''); setModeOverride('ask'); setHighlightedSuggestionId(null); setNotice('');
    markEditing(true); inputRef.current?.focus();
  };
  const cycleIntent = (reverse: boolean): void => {
    setModeOverride(nextIntent(mode, reverse)); setHighlightedSuggestionId(null); markEditing(true);
  };
  const onChatbarKeyDown = (event: ReactKeyboardEvent<HTMLInputElement>): void => {
    if (inputMethodOwnsKey(event, 'address_bar', 'browser')) return; // an input method's Enter picks no suggestion; its Esc keeps the draft
    if (event.key === 'Escape') {
      event.preventDefault();
      if (suggestionOpen) { markEditing(false); return; }
      onDraftChange(state.url ?? ''); setHighlightedSuggestionId(null); markEditing(false); event.currentTarget.blur();
      return;
    }
    // The intent button shows a Tab key cap, so Tab does exactly that: it changes the intent and the caret stays in
    // the field. Shift+Tab and Escape leave the field, so the keyboard is never trapped here.
    if (event.key === 'Tab' && !event.shiftKey) {
      event.preventDefault(); cycleIntent(false);
      return;
    }
    if (event.key === 'ArrowDown' && suggestionOpen) { event.preventDefault(); moveSuggestion(1); return; }
    if (event.key === 'ArrowUp' && suggestionOpen) { event.preventDefault(); moveSuggestion(-1); return; }
    if (event.key === 'Enter' && suggestionOpen) {
      event.preventDefault();
      if (selectedSuggestion) { activate(selectedSuggestion); reportFocusAfterSubmit(`suggestion:${selectedSuggestion.kind}`); }
      else if (typed.startsWith('@')) setNotice('Choose one agent with @ before asking.');
    }
  };
  const activeSecure = state.tabs.find((tab) => tab.id === state.active_tab_id)?.secure === true;
  const tabItems = buildTabItems(state, answer, onAction, (anchor, tabId) => setTabMenu({ ...anchor, tabId }));
  const activeTabId = answerSelected && answer?.activeAnswerId ? `answer:${answer.activeAnswerId}` : `page:${state.active_tab_id}`;
  return <>
        <div className="browser-chrome" {...(activeSecure ? { [SECURE_TEXT_ATTRIBUTE]: '' } : {})}>
        <BrowserTrail state={state} answer={answer} agentLabel={agentLabel} onAction={onAction} navigationDisabled={navigationDisabled} collapsed={trailCollapsed} width={trailWidth} maxWidth={trailMaxWidth} onToggle={onToggleTrail} onWidthChange={onTrailWidthChange} onWidthCommit={onTrailWidthCommit} />
        <div className="browser-chrome__main">
        <div
          className="browser-chrome__tabs">{trailCollapsed && <button type="button" className="browser-chrome__history-toggle target-size" aria-label="Show browser history" aria-expanded={false} onClick={onToggleTrail}>Show history</button>}<Tabs
          tabs={tabItems}
          activeTabId={activeTabId}
          onActiveTabChange={(id) => { if (id.startsWith('answer:')) answer?.onSelectAnswer(id.slice(7)); else { dispatchNavigation('switch_tab', undefined, { tab_id: id.slice(5) }); } }} nativePageOverlay
          onReorder={(id, to) => { if (id.startsWith('page:') && to < state.tabs.length) dispatchNavigation('move_tab', undefined, { tab_id: id.slice(5), to_index: to }); }}
          ariaLabel="Browser tabs"
          className="browser-chrome__tab-primitive" />
        <span className="browser-chrome__tab-count gormlin-visually-hidden" aria-label={`${state.tabs.length} browser tabs`}>{state.tabs.length}</span>
        <BrowserNewTabButtons onNewTab={() => dispatchNavigation('new_tab', 'about:blank')} onNewSecureTab={() => dispatchNavigation('new_secure_tab', 'about:blank')} />
        </div>
        <form ref={toolbarRef} className="browser-chrome__toolbar" onSubmit={submit} onBlur={handleFocusBoundaryBlur} aria-label={`${toolbarLabel} browser input`}>
        <BrowserNavButtons state={state} answerSelected={answerSelected} disabled={navigationDisabled} busy={navigationBusy} busyActions={busyActions} nativeLoading={nativeLoading} lifecycle={lifecycle} onNavigate={dispatchNavigation} />
        <div className="browser-chrome__chatbar" data-editing={editing} data-intent={mode} data-secure={activeSecure ? 'true' : undefined}>
        <button type="button" className="browser-chrome__mode target-size" aria-label={`Current intent ${toolbarLabel}; click to cycle`} onClick={() => { beginInputEditing(); setModeOverride(nextIntent(mode)); setHighlightedSuggestionId(null); }}><span className="browser-chrome__mode-icon" aria-hidden="true">{mode === 'ask' && !answerResting ? <AnswerIcon /> : <ArrowRightIcon />}</span>{toolbarLabel}<kbd>Tab</kbd>
        </button>{activeSecure && <BrowserSecureBadge />}{!answerSelected && !activeSecure && isHTTPS(state.url) && <span className="browser-chrome__lock" aria-label="HTTPS page">
        <LockIcon />
        </span>}
        <input ref={inputRef} value={answerFieldValue}
          onChange={(event) => { beginInputEditing(); setHighlightedSuggestionId(null); setNotice(''); onDraftChange(event.target.value); }}
          onFocus={(event) => { beginInputEditing(); selectAddress(event.currentTarget); }}
          onClick={(event) => selectAddress(event.currentTarget)}
          onKeyDown={onChatbarKeyDown} data-browser-chatbar-input="true"
          role="combobox"
          aria-label={toolbarLabel}
          aria-autocomplete="list"
          aria-expanded={suggestionOpen}
          aria-controls={suggestionOpen ? listboxId : undefined}
          aria-activedescendant={suggestionOpen && suggestionIndex >= 0 ? `${listboxId}-${suggestionIndex}` : undefined}
          placeholder={mode === 'ask' ? (askablePage(observedURL) === '' ? 'Ask an agent' : 'Ask about this page') : mode === 'command' ? 'Type a browser command' : (state.url ?? 'Search or enter URL')}
          spellCheck={false} />
        <BrowserZoomBadge tabId={state.active_tab_id} percent={state.tabs.find((tab) => tab.id === state.active_tab_id)?.zoom_percent ?? 100} onReset={() => onAction('page_zoom_reset')} />
        {hint !== '' && <span className="browser-chrome__hint">{hint}</span>}
        <button ref={sendRef} type="submit" className="browser-chrome__send target-size" aria-label={toolbarLabel} disabled={answerResting || typed === '' || (!submittingStop && (navigationDisabled || navigationBusy))}>
        <SendIcon />
        </button>
        </div>
        <BrowserToolbarActions state={state} navigationDisabled={targetControlsDisabled} panels={panels} onAction={onAction} onNavigate={dispatchNavigation} />
        </form>
        <BrowserPersistenceStatus state={state} activeSecure={activeSecure} busyActions={busyActions} onAction={onAction} />
        {suggestionOpen && <div ref={popupRef} className="browser-one-field__popup" data-browser-overlay="suggestions" data-browser-overlay-rect="suggestions" onBlur={handleFocusBoundaryBlur}>
        <BrowserOneFieldSuggestions
          id={listboxId}
          suggestions={suggestions}
          activeIndex={suggestionIndex}
          historyStatus={state.history_status}
          historyError={state.history_error}
          historyBusy={busyActions.has('retry_history')}
          onRetryHistory={() => { retryFocus.current = true; onAction('retry_history'); }}
          onActivate={activate} />
        </div>}{notice !== '' && <div className="browser-chrome__mode-notice" role="status">{notice}</div>}
        <BrowserPageAccess prompts={state.page_permissions ?? []} popups={state.popups ?? []} rules={state.page_permission_rules ?? []} rulesOpen={panels.open === 'site_rules'} onRulesClose={() => panels.hide('site_rules')} activeTabId={state.active_tab_id} disabled={targetControlsDisabled} dismissDisabled={dismissDisabled} onAction={onAction} />
        {panels.open === 'bookmarks' && <BrowserBookmarks bookmarks={state.bookmarks} disabled={navigationDisabled} onClose={() => panels.hide('bookmarks')} onAction={(action, url, options) => (action === 'navigate' ? dispatchNavigation(action, url, options) : onAction(action, url, options))} />}
        {findTabs.includes(findTab) && <BrowserFindBar key={findTab} find={state.find ?? null} lastQuery={lastFind.current} onQuery={(query) => { lastFind.current = query; }} focusRequest={findFocus} disabled={targetControlsDisabled} onAction={onAction} onClose={closeFind} />}
        {tabMenu !== null && state.tabs.some((tab) => tab.id === tabMenu.tabId) && <BrowserTabMenu anchor={tabMenu} tab={state.tabs.find((tab) => tab.id === tabMenu.tabId)!} openTabs={state.tabs.length} disabled={targetControlsDisabled} navigationDisabled={navigationDisabled} onAction={onAction} onClose={() => setTabMenu(null)} />}
      </div></div>
    {answerSelected && answer && <BrowserAnswerPage answer={answer} progress={state.source_progress?.operation_id === answer.operationId ? state.source_progress : null} onOpenLink={(url) => dispatchNavigation('new_tab', url)} onFollowUp={followUp} followUpDisabled={targetControlsDisabled || onAsk === undefined || activeTarget === undefined} />}
  </>;
}

export default BrowserChrome;
