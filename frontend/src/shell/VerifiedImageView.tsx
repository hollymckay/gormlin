import { useEffect, useRef, useState } from 'react';
import { Modal } from '../primitives/modal';
import { useFocusRing } from '../primitives/focus';
import StatusIndicator from '../primitives/status-indicator/StatusIndicator';
import { stateFor } from '../state-vocab';
import { useStoredVerifiedImage, useVerifiedImage, type VerifiedImageInput } from './useVerifiedImage';
import './VerifiedImageView.css';
import { useTranscriptRowValue } from './TranscriptRowState';
import { cancelImageFailures, reportImagePresented, reportImageUnavailable, type ImagePresentationContext } from './imagePresentationReceipt';

type Props = { readonly image: VerifiedImageInput; readonly alt: string; readonly className?: string; readonly rowStateKey?: string; readonly presentation?: ImagePresentationContext; readonly presentationRowKey?: string; readonly thumbnail?: boolean };

export function VerifiedImageView(props: Props) {
  return props.rowStateKey === undefined ? <LocalImageView {...props} /> : <TranscriptImageView {...props} rowStateKey={props.rowStateKey} />;
}

function LocalImageView({ image, alt, className = 'verifiedImageView__image', presentation, presentationRowKey, thumbnail }: Props) {
  const [open, setOpen] = useState(false);
  const verified = useVerifiedImage(image);
  return <ImageView image={image} alt={alt} className={className} open={open} setOpen={setOpen} verified={verified} presentation={presentation} presentationRowKey={presentationRowKey} thumbnail={thumbnail} />;
}

function TranscriptImageView({ image, alt, className = 'verifiedImageView__image', rowStateKey, presentation, presentationRowKey, thumbnail }: Props & { readonly rowStateKey: string }) {
  const [open, setOpen] = useTranscriptRowValue(rowStateKey, 'image.open', false);
  const verified = useStoredVerifiedImage(image, rowStateKey);
  return <ImageView image={image} alt={alt} className={className} open={open} setOpen={setOpen} verified={verified} presentation={presentation} presentationRowKey={presentationRowKey} thumbnail={thumbnail} rowKey={rowStateKey} />;
}

function ImageView({ image, alt, className, open, setOpen, verified, presentation, presentationRowKey, thumbnail = false, rowKey }: {
  readonly image: VerifiedImageInput; readonly alt: string; readonly className: string; readonly open: boolean;
  readonly setOpen: (next: boolean | ((current: boolean) => boolean)) => void;
  readonly verified: ReturnType<typeof useVerifiedImage>;
  readonly presentation?: ImagePresentationContext;
  readonly presentationRowKey?: string;
  readonly thumbnail?: boolean;
  readonly rowKey?: string;
}) {
  const triggerRef = useRef<HTMLButtonElement>(null);
  const focusRing = useFocusRing({ className: 'verifiedImageView__trigger target-size' });
  const presentationConversationId = presentation?.conversationId;
  const presentationSource = presentation?.source;
  useEffect(() => {
    if (presentationSource === undefined) return;
    const context = { conversationId: presentationConversationId, source: presentationSource };
    if (verified.status === 'failed') reportImageUnavailable(context, image.uri, image.size, verified.error ?? 'Image preview unavailable.');
    // Verified bytes are on screen: a failure still pending for this image is
    // no longer true and must not reach the agent as a 'did not see' note.
    else if (verified.status === 'ready') cancelImageFailures(context, image.uri);
  }, [image.size, image.uri, presentationConversationId, presentationSource, verified.error, verified.status]);
  useEffect(() => { if (verified.status === 'failed') setOpen(false); }, [verified.status]);
  if (verified.status === 'loading') return <div className={`verifiedImageView__status${className === 'verifiedImageView__image' ? ' verifiedImageView__status--loading' : ''}`}><StatusIndicator state={stateFor('loading')} /><span>Verifying image…</span></div>;
  if (verified.status === 'failed') return <div className="verifiedImageView__status" role="alert" data-failure-code="image-not-presented"><StatusIndicator state={stateFor('failed')} /><span>{presentation ? 'Image was not shown to the operator: ' : ''}{verified.error ?? 'Image preview unavailable.'}</span><button type="button" className="target-size" onClick={verified.retry}>Retry</button></div>;
  return <>
    <button {...focusRing} ref={triggerRef} type="button" aria-label={`View full size: ${alt}`} onClick={() => setOpen(true)}>
      <img key={verified.reloadKey} className={className} src={verified.src} alt={alt}
        loading={thumbnail ? 'lazy' : undefined} decoding={thumbnail ? 'async' : undefined}
        onLoad={() => { if (presentation) reportImagePresented(presentation, image.uri, image.size, presentationRowKey ?? rowKey); }} onError={verified.reportDecodeFailure} />
    </button>
    <Modal open={open} onClose={() => setOpen(false)} title={alt} returnFocusRef={triggerRef}>
      <img className="verifiedImageView__full" src={verified.src} alt={alt} onError={verified.reportDecodeFailure} />
    </Modal>
  </>;
}
