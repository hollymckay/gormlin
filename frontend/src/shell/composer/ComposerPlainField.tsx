import { useLayoutEffect, useRef } from 'react';
import { MAX_TEXTAREA_HEIGHT_PX } from '../composerInterface';
import type { ComposerFieldProps } from './composerFieldTypes';
import { textareaAtEdge } from './composerHistory';

/** The plain textarea the composer was before the editor: used only when the editor cannot start, so typing and sending always work. */
export function ComposerPlainField({ value, onChange, disabled, placeholder, describedBy, combobox, fieldRef, enterKeyHint, onKeyDown, onPaste, onFocus, onBlur, onPointer, onEdit }: ComposerFieldProps) {
  const local = useRef<HTMLTextAreaElement | null>(null);
  // The draft is also set by the host (Escape restore, edit-and-resend, tab switch), which fires no onChange.
  useLayoutEffect(() => {
    const el = local.current;
    if (el === null) return;
    el.style.height = 'auto';
    el.style.height = `${Math.min(el.scrollHeight, MAX_TEXTAREA_HEIGHT_PX)}px`;
  }, [value]);
  return <textarea
    ref={(el) => { local.current = el; fieldRef.current = el; }}
    className="gormlinComposer__textarea gormlin-focus-ring"
    data-conversation-input=""
    data-context-menu-editable=""
    data-context-menu-composer=""
    data-composer-field="plain"
    aria-label="Message"
    {...(combobox === null ? {} : { role: 'combobox', 'aria-expanded': true, 'aria-haspopup': 'listbox', 'aria-autocomplete': 'list', 'aria-controls': combobox['aria-controls'], 'aria-activedescendant': combobox['aria-activedescendant'] } as const)}
    aria-describedby={describedBy}
    placeholder={placeholder}
    value={value}
    disabled={disabled}
    rows={1}
    enterKeyHint={enterKeyHint}
    onFocus={(event) => onFocus(event.isTrusted)}
    onBlur={onBlur}
    onPointerDown={(event) => onPointer('down', event.pointerType, event.isTrusted)}
    onPointerUp={(event) => onPointer('up', event.pointerType, event.isTrusted)}
    onChange={(event) => { onEdit(); onChange(event.target.value); }}
    onKeyDown={(event) => { onKeyDown(event.nativeEvent, null, (direction) => textareaAtEdge(event.currentTarget, direction)); }}
    onPaste={(event) => { onPaste(event.nativeEvent); }}
  />;
}
