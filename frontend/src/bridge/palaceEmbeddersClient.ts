import { PalaceEmbeddersSchema } from './generated/providers.gen';
import type { PalaceEmbeddersReply } from './generated/providers.gen';
import type { ClientRequest } from './clientRequests';

export interface PalaceEmbeddersClient {
  /** Embedding models on the local Ollama and on each OpenAI-compatible account; reaches the network. */
  readonly readPalaceEmbedders: () => Promise<PalaceEmbeddersReply>;
}

export function palaceEmbeddersRequests(request: ClientRequest): PalaceEmbeddersClient {
  return {
    async readPalaceEmbedders() {
      return (await request('query', PalaceEmbeddersSchema, {}, [PalaceEmbeddersSchema], 60_000)) as PalaceEmbeddersReply;
    },
  };
}
