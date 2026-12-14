import type { MutableRefObject } from 'react';

/** What the caret is inside, when that changes what Enter means: a list item, a code block, a block quote or a heading. */
export type FieldStructure = 'list' | 'code' | 'quote' | 'heading' | null;

export interface ComposerFieldEvents {
  /** True when the key was the composer's (send, stop, slash menu, history); the field then does nothing with it. `atEdge` says whether the caret is on the field's first (up) or last (down) line. */
  readonly onKeyDown: (event: KeyboardEvent, structure: FieldStructure, atEdge: (direction: 'up' | 'down') => boolean) => boolean;
  /** True when the paste was images and was handled. */
  readonly onPaste: (event: ClipboardEvent) => boolean;
  readonly onStructure: (structure: FieldStructure) => void;
  readonly onFocus: (trusted: boolean) => void;
  readonly onBlur: () => void;
  readonly onPointer: (kind: 'down' | 'up', pointerType: string, trusted: boolean) => void;
  /** Fires on the first user edit after focus, for the input probe. */
  readonly onEdit: () => void;
}

/** One message field, rich (ComposerEditor) or plain (ComposerPlainField). The draft is always markdown text. */
export interface ComposerFieldProps extends ComposerFieldEvents {
  readonly value: string;
  readonly onChange: (next: string) => void;
  readonly disabled: boolean;
  readonly placeholder: string;
  readonly describedBy: string | undefined;
  /** The slash menu's combobox attributes while it is open, else null. */
  readonly combobox: Readonly<Record<string, string>> | null;
  /** Set to the focusable element (the editor surface or the plain textarea). */
  readonly fieldRef: MutableRefObject<HTMLElement | null>;
  /** The soft keyboard's Enter key label: 'enter' (a return arrow) where Enter makes a newline; undefined leaves the browser's own. */
  readonly enterKeyHint?: 'enter' | undefined;
}
