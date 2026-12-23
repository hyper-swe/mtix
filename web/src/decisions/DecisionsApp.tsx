/**
 * Wires the real REST client, the one-time-token session exchange and the
 * view together. Used by the custom element and by the mtix app. There is no
 * auth bypass: with no session the form says how to get one. Implements
 * MTIX-219.20 (B3); the exchange route belongs to MTIX-219.19.
 */
import { useSessionExchange } from "./useSessionExchange";
import { useLayoutEffect, useMemo } from "react";
import { pageBindings } from "./pageBinding";
import { createDecisionsClient, type DecisionsClient } from "./api";
import { DecisionsView, type DecisionsViewProps } from "./DecisionsView";
import { plainText } from "./format";

export interface DecisionsAppProps extends Omit<DecisionsViewProps, "client"> {
  apiBase?: string;
  announcedError?: string;
  /** Test seam: inject a client instead of building the real REST one. */
  client?: DecisionsClient;
  /** Test seam: the current location hash. */
  hash?: string;
}

function wsUrlFor(apiBase: string): string {
  const base = apiBase || window.location.origin;
  const u = new URL(base.startsWith("http") ? base : window.location.origin + base);
  u.protocol = u.protocol === "https:" ? "wss:" : "ws:";
  u.pathname = `${u.pathname.replace(/\/+$/, "")}/ws/events`;
  return u.toString();
}

export function DecisionsApp(props: DecisionsAppProps) {
  const { apiBase = "", client: injected, hash, announcedError, ...view } = props;
  const client = useMemo(() => injected ?? createDecisionsClient({ apiBase }), [injected, apiBase]);
  const { phase, error: exchangeError, routeNotice } = useSessionExchange(client, apiBase, hash, view.host);
  const opening = phase === "opening";
  const reader = useMemo(() => {
    if (!exchangeError && !opening) return client;
    // A failed exchange must not fall back to a previous session in this tab.
    const guest = injected ?? createDecisionsClient({ apiBase, storage: { getItem: () => null, setItem: () => {} } });
    return { ...guest, list: async (...args: Parameters<DecisionsClient["list"]>) =>
      ({ ...await guest.list(...args), viewer: undefined }) };
  }, [apiBase, client, exchangeError, injected, opening]);
  const wsFactory = useMemo(() => (typeof WebSocket === "undefined" ? undefined : (u: string) => new WebSocket(u)), []);
  // A transient guest reader can be cancelled before its first GET reaches
  // the server, after it has already spent the page's one open signal.
  const page = view.host ? pageBindings.get(view.host) : undefined;
  useLayoutEffect(() => {
    if (opening) page?.count(0);
  }, [opening, page]);
  if (phase === "mounting" || (opening && (injected || page))) return <p role="status">Opening session</p>;
  return (
    <>
      {opening && <p role="status">Opening session</p>}
      {/* Navigation announces dropped links. Keep the warning on later visits without replaying that alert. */}
      {exchangeError && exchangeError !== announcedError && <p role={page && routeNotice ? undefined : "alert"}>Session could not be opened: {plainText(exchangeError)}</p>}
      <DecisionsView key={apiBase} client={reader} wsFactory={wsFactory} wsUrl={view.transport === "poll" ? undefined : wsUrlFor(apiBase)} {...view} />
    </>
  );
}
