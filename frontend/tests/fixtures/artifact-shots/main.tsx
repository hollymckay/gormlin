// The artifact surfaces as the app draws them, over the host's own previews of the witness fixtures (tools/artifactshots
// writes data.json and the object store this page reads). ?view=collapsed|expanded|tab|board&card=<fixture name>.
// The application's own token entry point and component stylesheets, so the page paints what the app paints.
import '../../../src/tokens/index.css';
import '../../../src/artifacts/artifacts.css';
import { StrictMode, useEffect, useMemo, useState, type ReactNode } from 'react';
import { createRoot } from 'react-dom/client';
import { ToolCallRow } from '../../../src/shell/ToolCallRow';
import { TranscriptRowStateProvider } from '../../../src/shell/TranscriptRowState';
import { ArtifactToolCard } from '../../../src/shell/ArtifactToolCard';
import { ArtifactLibrary } from '../../../src/artifacts/ArtifactLibrary';
import { BoardReviewSlot } from '../../../src/review/BoardReviewSlot';
import { ArtifactSurfaceContext, type ArtifactSurfaceValue } from '../../../src/artifacts/artifactSurface';
import { bridgeArtifactClient } from '../../../src/artifacts/bridgeArtifactClient';
import { parseArtifactReceipt, type ArtifactReceipt } from '../../../src/artifacts/artifactTypes';
import type { ToolResultBlock } from '../../../src/shell/transcriptModel';
import { stateFor } from '../../../src/state-vocab';
import { reviewFixtureModel } from '../reviewFixtureModel';
import type { ReviewModel } from '../../../src/review/useReview';
import { readDiagnosticMetadata } from '../../../src/diagnostic/metadataRing';
import { createUIEventReporter } from '../../../src/diagnostic/uiEvent';
import './artifact-shots.css';

interface Card { name: string; block_kind: 'json' | 'text'; text: string; title: string }
interface Data { conversation: string; cards: Card[]; list: { receipts: unknown[] }; reads: Record<string, unknown>; previews: Record<string, unknown> }

/** The host's artifact routes, answered from data.json: what artifactsvc said for each fixture. */
function hostRequests(data: Data) {
  const refuse = (message: string) => Promise.resolve({ ok: false, failure: { code: 'ERR-HARNESS', message } });
  return {
    listArtifacts: async () => ({ ok: true, receipts: data.list.receipts, total: data.list.receipts.length }),
    readArtifact: async (id: string) => data.reads[id] ?? refuse('not in harness'),
    previewArtifact: async (req: { id: string; version: number; mode: string }) =>
      data.previews[`${req.id}|${req.version}|${req.mode}`] ?? refuse('no preview in harness'),
    openArtifactExternal: async () => refuse('The harness opens nothing.'),
    revealArtifact: async () => refuse('The harness reveals nothing.'),
  };
}

function Harness({ data }: { data: Data }) {
  const params = new URLSearchParams(window.location.search);
  const view = params.get('view') ?? 'collapsed';
  const card = data.cards.find((item) => item.name === params.get('card')) ?? data.cards[0];
  const client = useMemo(() => bridgeArtifactClient(hostRequests(data) as never), [data]);
  const receipts = useMemo(() => data.list.receipts.map((row) => parseArtifactReceipt(row)).filter((row): row is ArtifactReceipt => row !== null), [data]);
  const chosen = receipts.find((row) => row.title === card.title) ?? null;
  const surface: ArtifactSurfaceValue = useMemo(() => ({
    client, conversationId: data.conversation, revision: 0, boardSlotVisible: true,
    selection: chosen ? { conversationId: data.conversation, receipt: chosen, cause: 'library_select', nonce: 1, opener: null } : null,
    select: () => {}, clear: () => {}, openInTab: () => {}, registerSlot: () => () => {}, renderCard: (result) => <ArtifactToolCard result={result} />,
  }), [client, data, chosen]);
  const block: ToolResultBlock = card.block_kind === 'json' ? { kind: 'json', text: card.text } : { kind: 'text', text: card.text };
  let body: ReactNode;
  // expanded-two-blocks: the same receipt as a json block and again as a text block, as a result can carry it twice.
  const blocks: ToolResultBlock[] = view === 'expanded-two-blocks' ? [block, { kind: 'text', text: card.text }] : [block];
  if (view === 'collapsed' || view === 'expanded' || view === 'expanded-two-blocks') {
    body = <div className="shots__chat"><p className="shots__said">Here is the {card.title.toLowerCase()} artifact.</p>
      <ToolCallRow status={stateFor('completed')} name="artifact" summary={`create ${card.title}`} detail={card.text}
        defaultExpanded={view !== 'collapsed'} toolCallId={`toolu_${card.name}`} arguments={{ action: 'create', title: card.title }}
        startedAt="2026-11-30T22:10:13.000-08:00" completedAt="2026-11-30T22:10:14.000-08:00" blocks={blocks}
        rowStateKey={`shots-${card.name}-${view}`} conversationId={data.conversation} /></div>;
  } else if (view === 'tab') {
    body = <div className="shots__stage"><ArtifactLibrary client={client} conversation={data.conversation} selected={chosen} /></div>;
  } else {
    // board: no change pending, so the slot shows the artifact; board-change / board-artifact: the fixture changeset is
    // pending and the slot offers Change | Artifact (board-artifact clicks the Artifact tab once drawn).
    const fixture = { ...reviewFixtureModel(), leftNotice: null };
    const model = (view === 'board' ? { ...fixture, proposal: null, proposals: [], selected: '' } : fixture) as unknown as ReviewModel;
    body = <div className="shots__board"><BoardReviewSlot model={model} />{view === 'board-artifact' && <ClickTab name="Artifact" />}</div>;
  }
  return <ArtifactSurfaceContext.Provider value={surface}><TranscriptRowStateProvider>{body}</TranscriptRowStateProvider></ArtifactSurfaceContext.Provider>;
}

function ClickTab({ name }: { name: string }) {
  useEffect(() => {
    const timer = window.setTimeout(() => { Array.from(document.querySelectorAll<HTMLButtonElement>('[role=tab]')).find((tab) => tab.textContent?.startsWith(name))?.click(); }, 50);
    return () => window.clearTimeout(timer);
  }, [name]);
  return null;
}

function Loader() {
  const [data, setData] = useState<Data | null>(null);
  const [error, setError] = useState('');
  useEffect(() => { void fetch('./data.json').then((r) => r.json() as Promise<Data>).then(setData).catch((cause: unknown) => setError(String(cause))); }, []);
  if (error) return <p role="alert">Harness data could not be read: {error}</p>;
  return data ? <Harness data={data} /> : <p role="status">Loading harness data.</p>;
}

// Edge takes its shot at the page's load event. This picture is answered late by the harness server (./settle), which
// holds the load event until the previews, frames and their size messages have been drawn.
const settle = document.createElement('img');
settle.src = './settle'; settle.alt = ''; settle.hidden = true;
document.body.appendChild(settle);

// The app's own diagnostic ring, for the measurements (which artifact.* events the surfaces reported).
(window as unknown as { __shotsDiagnostics: typeof readDiagnosticMetadata }).__shotsDiagnostics = readDiagnosticMetadata;
// What the host would log: the app's UI event reporter is installed with a sender that records each event it sends (the
// host's route_ui_event.go logs one line per sent event; WARN/ERROR arrive merged with a repeat count).
const sent: { t: number; level: string; event: string; cause: string; repeat: number }[] = [];
createUIEventReporter(async (event) => { sent.push({ t: Math.round(performance.now()), level: event.level, event: event.event, cause: event.cause ?? '', repeat: Number(event.fields?.repeat ?? 1), ...(event.event.startsWith('artifact.frame_messages') ? { fields: event.fields } : {}) }); });
(window as unknown as { __shotsSent: (from: number) => { total: number; rows: typeof sent } }).__shotsSent = (from) => ({ total: sent.length, rows: sent.slice(from) });

const root = document.getElementById('root');
if (root === null) throw new Error('The harness root element is missing.');
createRoot(root).render(<StrictMode><Loader /></StrictMode>);
