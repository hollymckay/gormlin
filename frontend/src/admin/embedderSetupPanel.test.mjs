import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

// With a provider account as the embedder, the configured model names that
// provider's model, and the host refuses local Ollama setup
// (onboardinglocal.ErrEmbeddingAccountSelected). Admin therefore shows the
// Ollama setup panel only when the saved embedder is the local Ollama.
const panel = readFileSync(new URL('./GeneralPanel.tsx', import.meta.url), 'utf8');

test('the Ollama setup panel renders only for the local embedder', () => {
  const uses = panel.match(/<OllamaSetupPanel [^>]*\/>/g) ?? [];
  assert.equal(uses.length, 1);
  assert.match(panel, /\{saved\.embeddingAccount === '' && <OllamaSetupPanel setup=\{ollama\} \/>\}/);
});
