import { useMemo, useState } from "react";

type Status = {
  url: string;
  /** a retry loads the page again under a new key */
  reloadKey: number;
  state: "connecting" | "connected" | "failed";
  error: string | null;
};

export function useEmbedStatus(url: string) {
  const [status, setStatus] = useState<Status>({
    url,
    reloadKey: 0,
    state: "connecting",
    error: null,
  });

  let current = status;

  if (status.url !== url) {
    current = { url, reloadKey: status.reloadKey, state: "connecting", error: null };
    setStatus(current);
  }

  const actions = useMemo(
    () => ({
      loaded: () => setStatus((s) => ({ ...s, state: "connected", error: null })),
      failed: (error: string) => setStatus((s) => ({ ...s, state: "failed", error })),
      retry: () =>
        setStatus((s) => ({ ...s, reloadKey: s.reloadKey + 1, state: "connecting", error: null })),
    }),
    [],
  );

  return { state: current.state, error: current.error, reloadKey: current.reloadKey, ...actions };
}
