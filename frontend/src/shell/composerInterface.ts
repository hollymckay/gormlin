import type { ReactNode } from 'react';
import type { ComposerBinding, ComposerImage, ImageChooserCapture } from './composerTypes';
import type { ComposerManualRoute, ComposerModelOption } from './useComposerModelOptions';
import type { RouteModelChoice } from './routeModelChoice';
import type { PermissionTier, ResolvedPermissionTier } from '../bridge/permissionTierProjection';
import type { EffortChoice, ImageInputSupport } from '../bridge/modelCapabilities';
import type { InboxComposerControl } from './PendingInbox';
export interface ComposerProps {
  readonly draftStore?: { readonly getSnapshot: () => string; readonly subscribe: (listener: () => void) => () => void };
  /** Host-held model picker pins and recents (settings home). */
  readonly pickerPrefs?: import('./useModelPickerPrefs').ModelPickerPrefsController;
  /** Called with the trimmed, non-empty message text on send. */
  /** null/false means admission was refused; void remains accepted for non-inbox callers. */
  readonly onSend: (text: string, interrupt?: boolean) => string | null | boolean | void;
  /** Stops the currently attached conversation through its authoritative inbox. */
  readonly onStop?: () => void;
  /** A control beside Stop/Send in the field (Run in background), and its one-line note under the field. */
  readonly besideSend?: ReactNode;
  readonly fieldNote?: ReactNode;
  readonly inbox?: InboxComposerControl;
  /** Full model ID for the next message, or the empty-state label. */
  readonly modelLabel: string;
  /** Effective native effort token or provider_default from host readback. */
  readonly effortLevel: string | null;
  readonly effortOverride: string;
  readonly effortSource: 'chat' | 'agent' | 'admin' | 'model' | 'fallback';
  /** Selectable thinking-effort levels for the Effort chip menu. */
  readonly effortOptions?: readonly EffortChoice[];
  /** Saves a chat-scoped effort override; empty inherits the agent then Admin default. */
  readonly onEffortChange?: (level: string) => void;
  readonly effortBusy?: boolean;
  readonly effortError?: string | null;
  /** Go-resolved tier governing the next conversation turn, null when unavailable. */
  readonly accessTier: ResolvedPermissionTier | null;
  readonly accessDefaultTier?: PermissionTier | null;
  readonly onAccessTierChange?: (tier: PermissionTier | null) => void;
  readonly accessBusy?: boolean;
  readonly accessError?: string | null;
  /** No host disables the field and send action. */
  readonly noHost: boolean;
  readonly starting?: boolean;
  /** Capture chooser scope before opening the native picker. */
  readonly onAttach?: () => ImageChooserCapture | null;
  /** Attaches the files; returns the visible reason the whole batch was refused, or null. */
  readonly onImageFiles?: (files: readonly File[], capture: ImageChooserCapture | null) => string | null;
  readonly onImagePasteFeedback?: (message: string | null) => void;
  readonly images?: readonly ComposerImage[];
  readonly onRemoveImage?: (image: ComposerImage) => void;
  readonly imageImportAvailable?: boolean;
  /** Whether the selected model takes images (route-reported input modalities). */
  readonly imageInput?: ComposerImageInput;
  /** Ghost text shown while the field is empty. */
  readonly placeholder?: string;
  /** Usage strip slot. */
  readonly usageStrip?: ReactNode;
  readonly renderUsageStrip?: (settings: ReactNode) => ReactNode;
  /** Host-published bindings. */
  readonly bindings?: readonly ComposerBinding[];
  readonly selectedRouteModel?: RouteModelChoice | null;
  /** The host can resolve the saved model while the page is still reading it. */
  readonly modelChoicePending?: boolean;
  readonly preferredSelection?: boolean;
  readonly preferenceReason?: string;
  readonly modelSelectionReady?: boolean;
  readonly onModelChange?: (optionKey: string) => void;
  /** Saves the selected model as the default for new chats. */
  readonly onSetModelDefault?: () => void;
  readonly modelOptions?: readonly ComposerModelOption[];
  readonly manualRoutes?: readonly ComposerManualRoute[];
  readonly onManualModelChoice?: (routeId: string, modelId: string, mode: 'ordinary' | 'native_agent') => boolean;
  readonly onModelPickerFocus?: () => void;
  /** What a send without a model offers; without it the notice has no button. Each new modelMenuRequest opens the model menu. */
  readonly modelStep?: import('./ModelNeeded').ModelStep;
  readonly modelMenuRequest?: number;
  readonly modelPickerBusy?: boolean;
  readonly modelPickerLoading?: boolean;
  readonly onOpenProviderAdmin?: () => void;
  /** Present only while an account could run Auto and its decision model is missing: opens Auto's setup in Admin. */
  readonly onSetUpAuto?: () => void;
  /** Gormlin's sentence when the selected model's image generation is off for its account (imageOutputNotice.ts). */
  readonly imageOutputNotice?: string;
  readonly value?: string;
  /** Initial per-conversation draft for the uncontrolled editor. */
  readonly defaultValue?: string;
  readonly onValueChange?: (value: string) => void;
  readonly onFocusObservation?: (observation: ComposerFocusObservation) => void;
}

export interface ComposerFocusObservation {
  readonly observation_id: string;
  readonly point: 'focus-settled' | 'pointerdown-settled' | 'pointerup-settled';
  readonly pointer_type: string; // 'none' for focus without a pointer, else the event's own pointerType (bounded to 64 bytes)
  readonly document_has_focus: boolean;
  readonly active_element_category: 'composer' | 'other';
  readonly event_trusted: true;
  readonly settled: true;
}

/** hostsOtherMakers: the route serves many makers' models (routeServesOtherMakersModels). */
export interface ComposerImageInput { readonly support: ImageInputSupport; readonly model: string; readonly hostsOtherMakers: boolean }

/**
 * Plain words for the attach control and the attached-image note; none when the model accepts images,
 * and none when a model maker's own route (Anthropic, OpenAI, Google) simply did not list image input:
 * the maker publishes what its models accept. Unknown on a multi-maker host promises only what holds on
 * every route: a route that sends no images yet refuses by name at send, and a provider that rejects
 * images is named too.
 */
export function imageInputNotes(input: ComposerImageInput | undefined): { attach: string; attached: string } | null {
  if (!input || input.support === 'accepted' || (input.support === 'not_reported' && !input.hostsOtherMakers)) return null;
  const model = input.model || 'The selected model';
  const mid = input.model || 'the selected model'; // mid-sentence the fallback is lowercase
  return input.support === 'not_accepted'
    ? { attach: `${model} does not accept images`,
      attached: `${model} does not accept images, so Gormlin won't send this image to it. Remove the image to send the text, or choose a model marked “Accepts images”.` }
    : { attach: `Image support for ${mid} was not reported`,
      attached: `Gormlin does not know whether ${mid} accepts images. If it can't take them, you'll be told why when you send, and can remove the image.` };
}

export const DEFAULT_PLACEHOLDER = 'Message…';
export const MAX_TEXTAREA_HEIGHT_PX = 200;

export function clipboardImages(data: DataTransfer): File[] {
  const files = Array.from(data.files).filter((file) => file.type.startsWith('image/'));
  if (files.length > 0) return files;
  return Array.from(data.items)
    .filter((item) => item.kind === 'file' && item.type.startsWith('image/'))
    .map((item) => item.getAsFile())
    .filter((file): file is File => file !== null);
}
