import { useEffect, useMemo, useRef } from 'react';
import { EditorContent, useEditor } from '@tiptap/react';
import type { Editor } from '@tiptap/core';
import { Slice } from '@tiptap/pm/model';
import { Selection } from '@tiptap/pm/state';
import type { EditorView } from '@tiptap/pm/view';
import './composerEditor.css';
import { composerExtensions } from './composerExtensions';
import { applyDraft, clipboardTextParser, composerWarn, keepTypedTextLiteral, serializeDraft } from './composerMarkdown';
import { continueList } from './listEnter';
import { COMPOSER_QUOTE_EVENT, prependQuote } from './composerQuote';
import type { ComposerFieldProps, FieldStructure } from './composerFieldTypes';
import { reportActiveUIEvent } from '../../diagnostic/uiEvent';

const DYNAMIC_ATTRIBUTES = ['role', 'aria-label', 'aria-multiline', 'aria-describedby', 'aria-disabled', 'aria-placeholder', 'tabindex',
  'aria-expanded', 'aria-haspopup', 'aria-autocomplete', 'aria-controls', 'aria-activedescendant', 'enterkeyhint'] as const;

/** Whether the caret is on the visual first (up) or last (down) line of the whole document. */
function editorAtEdge(view: EditorView, direction: 'up' | 'down'): boolean {
  const { selection, doc } = view.state;
  if (!selection.empty) return false;
  const edge = direction === 'up' ? Selection.atStart(doc) : Selection.atEnd(doc);
  if (edge.$from.start() !== selection.$from.start()) return false;
  return view.endOfTextblock(direction);
}

function structureOf(editor: Editor): FieldStructure {
  if (editor.isActive('codeBlock')) return 'code';
  if (editor.isActive('listItem')) return 'list';
  if (editor.isActive('blockquote')) return 'quote';
  return editor.isActive('heading') ? 'heading' : null;
}

/** The accessible name, role and state of the editor surface. A contenteditable is a textbox only if it says so. */
function syncAttributes(dom: HTMLElement, { disabled, describedBy, placeholder, combobox, enterKeyHint }: Pick<ComposerFieldProps, 'disabled' | 'describedBy' | 'placeholder' | 'combobox' | 'enterKeyHint'>): void {
  const wanted: Record<string, string | undefined> = combobox === null
    ? { role: 'textbox', 'aria-multiline': 'true' }
    : { role: 'combobox', ...combobox };
  wanted['aria-label'] = 'Message';
  wanted['aria-describedby'] = describedBy;
  wanted['aria-disabled'] = disabled ? 'true' : undefined;
  wanted['aria-placeholder'] = placeholder;
  wanted.tabindex = disabled ? '-1' : '0';
  wanted.enterkeyhint = enterKeyHint;
  for (const name of DYNAMIC_ATTRIBUTES) {
    const value = wanted[name];
    if (value === undefined) dom.removeAttribute(name); else if (dom.getAttribute(name) !== value) dom.setAttribute(name, value);
  }
}

/**
 * The composer's message field: a ProseMirror editor (TipTap) that renders markdown as it is typed and continues lists.
 * The host and the model still take markdown text: onChange carries the document serialized as markdown, and a draft the
 * host sets arrives as markdown in `value`.
 */
export function ComposerEditor(props: ComposerFieldProps) {
  const latest = useRef(props);
  latest.current = props;
  const emitted = useRef<string | null>(props.value);
  const editorRef = useRef<Editor | null>(null);
  const structure = useRef<FieldStructure>(null);
  const extensions = useMemo(() => composerExtensions(() => latest.current.placeholder), []);

  const editor = useEditor({
    extensions,
    content: props.value,
    contentType: 'markdown',
    editable: !props.disabled,
    onUpdate: ({ editor: ed }) => {
      const next = serializeDraft(ed);
      emitted.current = next;
      latest.current.onEdit();
      latest.current.onChange(next);
    },
    onSelectionUpdate: ({ editor: ed }) => reportStructure(ed),
    onContentError: ({ error }) => composerWarn('composer.markdown.parse_failed', error, { where: 'content_error' }),
    editorProps: {
      attributes: { class: 'gormlinComposer__textarea gormlin-focus-ring', 'data-conversation-input': '', 'data-context-menu-editable': '',
        'data-context-menu-composer': '', 'data-composer-field': 'rich', spellcheck: 'true' },
      clipboardTextParser: (text, _context, _plain, view) => {
        const ed = editorRef.current;
        return ed === null ? Slice.empty : clipboardTextParser(ed, text, view);
      },
      handleKeyDown: (view, event) => {
        try {
          const ed = editorRef.current;
          const where = ed === null ? null : structureOf(ed);
          const handled = latest.current.onKeyDown(event, where, (direction) => editorAtEdge(view, direction));
          if (!handled && ed !== null && where === 'list' && event.key === 'Enter' && !event.shiftKey && !event.ctrlKey && !event.metaKey && !event.isComposing && event.keyCode !== 229) {
            if (continueList(ed)) { event.preventDefault(); return true; }
          }
          if (handled) event.preventDefault();
          return handled;
        } catch (error) {
          composerWarn('composer.editor.key_failed', error, { key: event.key.slice(0, 16), ctrl: event.ctrlKey, shift: event.shiftKey });
          return false;
        }
      },
      handlePaste: (_view, event) => latest.current.onPaste(event),
      handleDOMEvents: {
        focus: (_view, event) => { latest.current.onFocus(event.isTrusted); return false; },
        blur: () => { latest.current.onBlur(); return false; },
        pointerdown: (_view, event) => { latest.current.onPointer('down', (event as PointerEvent).pointerType, event.isTrusted); return false; },
        pointerup: (_view, event) => { latest.current.onPointer('up', (event as PointerEvent).pointerType, event.isTrusted); return false; },
      },
    },
  });

  editorRef.current = editor;

  function reportStructure(ed: Editor): void {
    const next = structureOf(ed);
    if (next === structure.current) return;
    structure.current = next;
    latest.current.onStructure(next);
  }

  // Draft set by the host (tab switch, Escape restore, edit-and-resend, slash insert, send clearing it). What this
  // field itself just emitted is already in the document and is not applied back.
  useEffect(() => {
    if (editor === null || editor.isDestroyed || props.value === emitted.current) return;
    applyDraft(editor, props.value);
    emitted.current = props.value;
    reportStructure(editor);
  }, [editor, props.value]);

  // false: TipTap otherwise reports this as an edit, and a box that was just built would empty the draft.
  useEffect(() => { if (editor !== null && !editor.isDestroyed) editor.setEditable(!props.disabled, false); }, [editor, props.disabled]);

  // The placeholder is a decoration: it is re-read when its words change (a host connecting, say).
  useEffect(() => {
    if (editor === null || editor.isDestroyed) return;
    editor.view.dispatch(editor.state.tr.setMeta('addToHistory', false));
  }, [editor, props.placeholder]);

  useEffect(() => {
    if (editor === null || editor.isDestroyed) return undefined;
    const dom = editor.view.dom as HTMLElement;
    props.fieldRef.current = dom;
    keepTypedTextLiteral(editor);
    const onQuote = (event: Event): void => {
      const quoted = (event as CustomEvent<string>).detail;
      if (typeof quoted !== 'string') return;
      latest.current.onChange(prependQuote(serializeDraft(editor), quoted));
      dom.focus();
    };
    dom.addEventListener(COMPOSER_QUOTE_EVENT, onQuote);
    reportActiveUIEvent({ level: 'debug', event: 'composer.editor.ready', surface: 'shell', fields: { chars: props.value.length } });
    return () => { dom.removeEventListener(COMPOSER_QUOTE_EVENT, onQuote); if (props.fieldRef.current === dom) props.fieldRef.current = null; };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- fieldRef is a stable ref; value is read once for the log
  }, [editor]);

  useEffect(() => {
    if (editor !== null && !editor.isDestroyed) syncAttributes(editor.view.dom as HTMLElement, props);
  });

  return <EditorContent editor={editor} className="gormlinComposer__editorHost" />;
}
