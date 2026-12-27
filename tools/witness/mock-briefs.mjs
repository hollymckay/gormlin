// Canned documents the mock model answers a host summary or handoff request with (split out of mock-model.mjs to keep it small).
// Canned documents in the host's brief shape (internal/contextbrief.Headings). They carry markers but no
// WITNESS_ trigger words: they come back as context in later requests, where a trigger would fire again.
const brief = (marker, drop = false) => ['REQUESTS:', '- "continue the witness work" (time unknown) - open',
  drop ? 'RULINGS: none' : 'RULINGS:\n- "keep every witness brief in the host shape" (time unknown)',
  `NOW: continuing the witness work; next action: reply in one line. ${marker}`, 'PLAN: reply once; done when the reply is sent.',
  drop ? 'IN FLIGHT: none' : 'IN FLIGHT:\n- witness job wit-job-0001: running at the cut; reply once when it ends',
  'FACTS: observed: the mock model wrote this brief.', 'CHANGES: none; not verified', 'DEAD ENDS: none',
  'OPEN QUESTIONS: none', 'WHERE TO LOOK: mock-model.jsonl in the witness out folder'].join('\n');
export const SUMMARY_BRIEF = brief('WITNESS_SUMMARY_MARKER');
export const SUMMARY_DROP = brief('WITNESS_SUMMARY_MARKER', true); // drops the ruling and the in-flight id: the carry WARN
export const SUMMARY_BAD = 'Witness summary written without the brief headings. WITNESS_SUMMARY_MARKER';
export const HANDOFF_BRIEF = brief('WITNESS_HANDOFF_MARKER: continue the witness work from here.');
export const HANDOFF_BAD = 'WITNESS_HANDOFF_MARKER: continue the witness work from here.';
