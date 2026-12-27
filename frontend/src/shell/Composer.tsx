import { attachReceipt } from './composerAttachReceipts';
import { memo, useEffect, useId, useRef, useState, useSyncExternalStore } from 'react';
import '../primitives/focus';
import '../primitives/target-size/target-size.css';
import './a11y.css';
import './Composer.css';
import './ComposerControls.css';
import './ComposerCompact.css';
import './ComposerChip.css';
import './ComposerStop.css';
import type { ComposerBinding } from './composerTypes';
import type { ComposerImage, ImageChooserCapture } from './composerTypes';
import type { ComposerManualRoute, ComposerModelOption } from './useComposerModelOptions';
import type { RouteModelChoice } from './routeModelChoice';
import type { EffortChoice } from '../bridge/modelCapabilities';
import { ComposerImageChips } from './ComposerImageChips';
import { ComposerChipView, EffortChipSelect, BindingChipSelect } from './ComposerChips';
import { AccessChip } from './AccessChip';
import { ImageOutputChip } from './ImageOutputChip';
import { SlashMenu } from './SlashMenu';
import { useSlashMenu } from './useSlashMenu';
import { runsInShell } from './slashCommands';
import { recordDiagnosticMetadata } from '../diagnostic/metadataRing';
import { inputMethodOwnsKey } from '../primitives/keyboard/inputMethodKey';

export type { ComposerProps, ComposerFocusObservation } from './composerInterface';
import { DEFAULT_PLACEHOLDER, imageInputNotes, type ComposerProps, type ComposerFocusObservation } from './composerInterface';
import { ComposerQueueJump } from './ComposerQueueJump';
import { ComposerStopNote } from './ComposerStopNote';
import { ComposerField } from './composer/ComposerField';
import { pasteImages } from './composer/composerPaste';
import type { FieldStructure } from './composer/composerFieldTypes';
import { interruptHintFor, structureHintFor } from './composer/composerHints';
import { useTouchEnter } from './composer/useTouchEnter';
import { dispatchComposerSend } from './composerSendAdmission';
import { useComposerHistory } from './composer/useComposerHistory';
import { ModelNeededNotice, useModelNeeded } from './ModelNeeded';

const emptyDraftSnapshot = () => '';
const emptyDraftSubscribe = () => () => undefined;

export const Composer = memo(function Composer({
  onSend,
  onStop,
  besideSend,
  fieldNote,
  inbox,
  modelLabel,
  effortLevel,
  effortOverride,
  effortSource,
  effortOptions = [],
  onEffortChange,
  effortBusy = false,
  effortError = null,
  accessTier,
  accessDefaultTier = null,
  onAccessTierChange,
  accessBusy = false,
  accessError = null,
  noHost,
  starting = false,
  onAttach,
  onImageFiles,
  onImagePasteFeedback,
  images = [],
  onRemoveImage,
  imageImportAvailable = false,
  imageInput,
  placeholder = DEFAULT_PLACEHOLDER,
  usageStrip,
  renderUsageStrip,
  bindings = [],
  selectedRouteModel = null,
  modelChoicePending = false,
  preferredSelection = false,
  preferenceReason = '',
  onModelChange,
  onSetModelDefault,
  modelOptions,
  manualRoutes,
  onManualModelChoice,
  onModelPickerFocus, modelStep, modelMenuRequest,
  modelPickerLoading = false,
  onOpenProviderAdmin,
  onSetUpAuto,
  pickerPrefs,
  imageOutputNotice,
  draftStore,
  value: controlledValue,
  defaultValue,
  onValueChange,
  onFocusObservation,
}: ComposerProps) {
  const sharedDraft = useSyncExternalStore(draftStore?.subscribe ?? emptyDraftSubscribe,
    draftStore?.getSnapshot ?? emptyDraftSnapshot, draftStore?.getSnapshot ?? emptyDraftSnapshot);
  const [value, setValue] = useState(defaultValue ?? '');
  useEffect(() => { if (controlledValue === undefined) setValue(defaultValue ?? ''); }, [controlledValue, defaultValue]);
  const draft = controlledValue ?? (draftStore ? sharedDraft : value);
  const updateValue = (next: string) => { if (controlledValue === undefined && !draftStore) setValue(next); onValueChange?.(next); };
  const fieldRef = useRef<HTMLElement | null>(null);
  const [structure, setStructure] = useState<FieldStructure>(null);
  const inputProbe = useRef({ keySeen: false, changeSeen: false });
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const chooserCapture = useRef<ImageChooserCapture | null>(null);
  const idPrefix = useId().replace(/:/g, '');
  // Phone view on a touch screen: a soft keyboard has no Shift, so Enter is a newline and the buttons send.
  const touchEnter = useTouchEnter();
  const interruptHintText = interruptHintFor(touchEnter);
  const history = useComposerHistory(draft, updateValue);
  const editDraft = (next: string) => { history.clear(); updateValue(next); };

  const hasText = draft.trim().length > 0;
  const hasReadyImage = images.some((image) => image.state === 'ready' && image.canonical !== undefined);
  const hasBlockedImage = images.some((image) => image.state !== 'ready' || image.canonical === undefined);
  const hasFailedImage = images.some((image) => image.state === 'failed' || image.state === 'aborted');
  const stopping = inbox?.stopNote?.state === 'stopping';
  const stopAction = inbox?.busy === true && !hasText && images.length === 0 && onStop !== undefined;
  const needsModel = !selectedRouteModel && !modelChoicePending && !inbox?.busy && !(images.length === 0 && runsInShell(draft));
  const modelNeeded = useModelNeeded(needsModel);
  const sendDisabled = stopAction ? noHost : noHost || (!hasText && !hasReadyImage) || hasBlockedImage;
  const fieldState = noHost ? 'disabled' : hasText ? 'typed' : 'empty';
  const sendReason = stopAction ? undefined : noHost
    ? 'Send unavailable: no agent host is connected.'
    : needsModel ? 'Choose a model before sending.'
    : hasBlockedImage
        ? hasFailedImage ? 'Remove the failed attachment to send.' : 'Send unavailable: wait for attached files to finish, or remove them.'
      : !hasText && !hasReadyImage
        ? 'Send unavailable: enter a message or attach a file.'
        : undefined;
  const sendReasonId = `${idPrefix}-send-reason`;
  const attachReasonId = `${idPrefix}-attach-reason`;
  const effortErrorId = `${idPrefix}-effort-error`;
  const accessErrorId = `${idPrefix}-access-error`;
  const attachDisabled = noHost || onAttach === undefined || onImageFiles === undefined || !imageImportAvailable;
  const imageNotes = imageInputNotes(imageInput);
  const attachLabel = attachDisabled ? 'File attachments unavailable' : imageNotes ? `Attach file (${imageNotes.attach})` : 'Attach file';
  const interruptHint = inbox?.busy === true && !stopAction;
  const hintText = starting ? '' : [interruptHint ? interruptHintText : '', structure === null ? '' : structureHintFor(structure, touchEnter)].filter(Boolean).join(' ');
  const hintId = `${idPrefix}-hint`;
  const sendDescribedBy = [sendReason === undefined ? '' : sendReasonId, hintText === '' ? '' : hintId].filter(Boolean).join(' ') || undefined;

  function observeFocus(point: ComposerFocusObservation['point'], pointerType: ComposerFocusObservation['pointer_type'], trusted: boolean): void {
    if (!trusted || onFocusObservation === undefined) return;
    const observationId = globalThis.crypto?.randomUUID?.();
    if (observationId === undefined) return;
    requestAnimationFrame(() => {
      const input = fieldRef.current;
      if (input === null) return;
      onFocusObservation({ observation_id: observationId, point, pointer_type: pointerType,
        document_has_focus: document.hasFocus(), active_element_category: document.activeElement === input ? 'composer' : 'other',
        event_trusted: true, settled: true });
    });
  }

  function commitSend(interrupt = false): void {
    const trimmed = draft.trim();
    if ((trimmed.length === 0 && !hasReadyImage) || noHost || sendDisabled) return;
    if (needsModel) { modelNeeded.ask(); return; }
    if (!dispatchComposerSend(onSend, draft, interrupt)) return;
    history.record(draft);
    if (controlledValue === undefined) updateValue('');
  }

  const slash = useSlashMenu({ draft, disabled: noHost || history.recalling, setDraft: editDraft, run: (text) => {
    // The draft may still be "/ne": what runs is the chosen row's text.
    if ((sendDisabled || needsModel) && !(images.length === 0 && runsInShell(text))) { if (needsModel) modelNeeded.ask(); return false; }
    if (!dispatchComposerSend(onSend, text, false)) return false;
    history.record(text);
    if (controlledValue === undefined) updateValue('');
    return true;
  } });

  /** True when the key was the composer's. In a list or code block plain Enter is the editor's (new item, new line). */
  function handleKeyDown(event: KeyboardEvent, inStructure: FieldStructure, atEdge: (direction: 'up' | 'down') => boolean): boolean {
    if (!inputProbe.current.keySeen) {
      inputProbe.current.keySeen = true;
      recordDiagnosticMetadata('composer.key.received', { focused: document.activeElement === fieldRef.current,
        category: event.key === 'Enter' ? 'enter' : event.key.length === 1 ? 'character' : 'control' });
    }
    // A key the input method is composing with accepts or cancels its text: it sends nothing and works no slash row.
    if (inputMethodOwnsKey(event, 'composer', 'chat')) return false;
    if (slash.onKeyDown(event)) return true;
    if (event.key === 'Escape' && inbox?.escape()) { event.preventDefault(); event.stopPropagation(); return true; }
    if (history.onKeyDown(event, atEdge)) return true;
    if (event.key !== 'Enter' || event.shiftKey) return false;
    const withModifier = event.ctrlKey || event.metaKey;
    // Plain Enter is the editor's (a newline) on a touch phone and inside any structure (list, code, quote, heading).
    if (!withModifier && (touchEnter || inStructure !== null)) return false;
    event.preventDefault();
    commitSend(withModifier);
    return true;
  }

  const handlePaste = (event: ClipboardEvent): boolean => pasteImages(event, { field: fieldRef.current, attachDisabled, onAttach, onImageFiles, onImagePasteFeedback });

  const composerSettings = starting ? <ComposerChipView name="Model" label="Starting…" /> : <>
          {bindings.length > 0 || modelOptions !== undefined ? <BindingChipSelect bindings={bindings} options={modelOptions} selectedRouteModel={selectedRouteModel} preferredSelection={preferredSelection} preferenceReason={preferenceReason} disabled={noHost || onModelChange === undefined} loading={modelPickerLoading} onFocus={onModelPickerFocus} openRequest={modelMenuRequest} onChange={onModelChange} onSetDefault={onSetModelDefault} onOpenAdmin={onOpenProviderAdmin} onSetUpAuto={onSetUpAuto} prefs={pickerPrefs} /> : <ComposerChipView name="Model" label={modelLabel} showActivity />}
          <EffortChipSelect level={effortOverride} effective={effortLevel} source={effortSource} options={effortOptions} disabled={noHost || onEffortChange === undefined || effortBusy} errorId={effortError !== null ? effortErrorId : undefined} onChange={onEffortChange} />
          <AccessChip permission={accessTier} defaultTier={accessDefaultTier} disabled={noHost || accessBusy || onAccessTierChange === undefined}
            error={accessError} errorId={accessErrorId} onChange={onAccessTierChange} />
          {imageOutputNotice && <ImageOutputChip notice={imageOutputNotice} onOpenAdmin={onOpenProviderAdmin} />}
  </>;

  return (
    <div className="gormlinComposer">
      <div className="gormlinComposer__inner">
        <SlashMenu menu={slash} />
        <div className="gormlinComposer__field" data-state={fieldState}>
          <ComposerField
            value={draft}
            onChange={editDraft}
            disabled={noHost}
            placeholder={noHost ? 'No agent host connected.' : placeholder}
            describedBy={sendDescribedBy}
            combobox={slash.open ? { 'aria-expanded': 'true', 'aria-haspopup': 'listbox', 'aria-autocomplete': 'list', 'aria-controls': slash.listId, 'aria-activedescendant': slash.optionId(slash.active) } : null}
            fieldRef={fieldRef}
            enterKeyHint={touchEnter ? 'enter' : undefined}
            onKeyDown={handleKeyDown}
            onPaste={handlePaste}
            onStructure={setStructure}
            onFocus={(trusted) => { inputProbe.current = { keySeen: false, changeSeen: false }; recordDiagnosticMetadata('composer.focus', { active: document.activeElement === fieldRef.current }); observeFocus('focus-settled', 'none', trusted); }}
            onBlur={() => recordDiagnosticMetadata('composer.blur', { key_seen: inputProbe.current.keySeen, change_seen: inputProbe.current.changeSeen })}
            onPointer={(kind, pointerType, trusted) => observeFocus(kind === 'down' ? 'pointerdown-settled' : 'pointerup-settled', pointerType.slice(0, 64) || 'none', trusted)}
            onEdit={() => { if (!inputProbe.current.changeSeen) { inputProbe.current.changeSeen = true; recordDiagnosticMetadata('composer.change.received', { focused: document.activeElement === fieldRef.current }); } }}
          />
          <div className="gormlinComposer__actions">
            <button
              type="button"
              className="gormlinComposer__iconButton gormlinComposer__attach target-size"
              aria-label={attachLabel}
              title={attachLabel}
              data-image-input={imageInput?.support}
              aria-describedby={attachDisabled ? attachReasonId : undefined}
              disabled={attachDisabled}
              onClick={() => { const capture = onAttach?.() ?? null; chooserCapture.current = capture; attachReceipt('picker_click', { capture: capture !== null }); if (capture !== null) fileInputRef.current?.click(); }}
            >
              <svg width="16" height="16" viewBox="0 0 18 18" fill="none" stroke="currentColor" strokeWidth="1.5" aria-hidden="true">
                <path d="M12.8 8.2 8.3 12.7a2.6 2.6 0 1 1-3.7-3.7l5-5a1.8 1.8 0 1 1 2.6 2.6l-5 5a1 1 0 1 1-1.4-1.4l4.3-4.3" />
              </svg>
            </button>
            <input ref={fileInputRef} type="file" multiple hidden onChange={(event) => {
              attachReceipt('picker_change', { delivered: event.target.files?.length ?? 0, capture: chooserCapture.current !== null });
              if (event.target.files !== null && event.target.files.length > 0) onImagePasteFeedback?.(onImageFiles?.(Array.from(event.target.files), chooserCapture.current) ?? null);
              chooserCapture.current = null; event.target.value = '';
            }} />
            {besideSend}
            <ComposerQueueJump visible={interruptHint} canSendNow={!sendDisabled} stopping={stopping} onSendNow={() => commitSend(true)} onStop={onStop} />
            <button
              type="button"
              className="gormlinComposer__iconButton gormlinComposer__send target-size"
              aria-label={stopAction ? 'Stop current chat' : inbox?.busy ? 'Send message to the running agent' : 'Send message'}
              title={stopAction ? 'Stop' : sendDisabled && sendReason !== undefined ? sendReason : interruptHint ? `Send: ${interruptHintText}` : 'Send'}
              aria-describedby={sendDescribedBy}
              data-stopping={stopAction && stopping ? '' : undefined}
              disabled={sendDisabled}
              onClick={() => stopAction ? onStop?.() : commitSend()}
            >
              <svg width="15" height="15" viewBox="0 0 18 18" fill="none" stroke="currentColor" strokeWidth="1.7" aria-hidden="true">
                {stopAction ? <rect x="4" y="4" width="10" height="10" rx="1" fill="currentColor" stroke="none" />
                  : <path d={inbox?.busy ? 'M4 9h10M9 4v10' : 'M3 9h11M9.6 4.4 14.2 9l-4.6 4.6'} />}
              </svg>
            </button>
          </div>
        </div>

        {hintText !== '' ? <p className="gormlinComposer__hint" id={hintId}>{hintText}</p> : null}
        <ComposerStopNote note={inbox?.stopNote} />
        {modelNeeded.shown && <ModelNeededNotice step={modelStep} />}
        {fieldNote}
        <ComposerImageChips images={images} onRemove={onRemoveImage ?? (() => undefined)} />
        {hasBlockedImage && hasFailedImage && !stopAction ? <p className="gormlinComposer__imageNote" id={sendReasonId} role="status">{sendReason}</p> : null}
        {imageNotes && images.some((image) => image.canonical?.type !== 'document') ? (
          <p className="gormlinComposer__imageNote" role="status" data-image-input={imageInput?.support}>{imageNotes.attached}</p>
        ) : null}

        {renderUsageStrip ? <div className="gormlinComposer__usageSlot">{renderUsageStrip(composerSettings)}</div> : <>
          <div className="gormlinComposer__chipRow" role="group" aria-label="Composer settings">{composerSettings}</div>
          {usageStrip !== undefined && <div className="gormlinComposer__usageSlot">{usageStrip}</div>}
        </>}
      </div>

      {sendReason !== undefined && !(hasBlockedImage && hasFailedImage && !stopAction) ? (
        <span id={sendReasonId} className="gormlin-visually-hidden">
          {sendReason}
        </span>
      ) : null}
      {attachDisabled ? (
        <span id={attachReasonId} className="gormlin-visually-hidden">
          Attachments are unavailable in this host state.
        </span>
      ) : null}
      {effortError !== null ? (
        <span id={effortErrorId} className="gormlin-visually-hidden">
          {effortError}
        </span>
      ) : null}
    </div>
  );
});

export default Composer;
