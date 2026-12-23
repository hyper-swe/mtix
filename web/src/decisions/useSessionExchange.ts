import { useMemo, useSyncExternalStore } from "react";
import type { DecisionsClient } from "./api";
import { documentSessions, SessionStore } from "./sessionStore";

export function useSessionExchange(client: DecisionsClient, base: string, hash?: string, host?: Element | null) {
  const simulated = hash !== undefined;
  const store = useMemo(() => simulated ? new SessionStore() : documentSessions(document), [simulated]);
  const binding = useMemo(() => store.binding(base.replace(/\/+$/, ""), client, hash, host), [base, client, hash, host, store]);
  return useSyncExternalStore(binding.subscribe, binding.snapshot);
}
