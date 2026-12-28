import { useCallback, useEffect, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { acrossDrops } from '../bridge/acrossDrops';
import type { CompatPreset } from '../bridge/generated/providers.gen';
import { adminErrorText } from './adminErrorText';

/** The host's OpenAI-compatible host presets, read once per mount; `failure` is a cause word, never a guessed list. */
export function useCompatPresets(client: HostClient) {
  const [presets, setPresets] = useState<readonly CompatPreset[] | null>(null);
  const [failure, setFailure] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let live = true;
    setFailure(null);
    acrossDrops(client, () => client.readCompatPresets()).then((reply) => { if (live) setPresets(reply.presets); },
      (cause) => { if (live) setFailure(adminErrorText(cause, 'Not confirmed')); });
    return () => { live = false; };
  }, [client, attempt]);
  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  return { presets, failure, retry };
}
