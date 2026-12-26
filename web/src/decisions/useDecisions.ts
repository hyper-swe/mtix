/**
 * Polling and event-hint loading for the Decisions view (ADR-008 section 9.3).
 * transport "poll" polls at pollInterval seconds (default 10, minimum 2).
 * transport "events" (default) listens on /ws/events as a hint only, with a
 * slow safety poll; with no reachable stream it falls back to pollInterval.
 * Implements MTIX-219.20 (B3).
 */
import { useEffect, useMemo, useState, useSyncExternalStore } from "react";
import type { DecisionsClient, ListParams } from "./api";
import type { ViewWindow } from "./pageBinding";
import { RefreshQueue } from "./refreshQueue";

export const DEFAULT_POLL_SECONDS = 10;
export const MIN_POLL_SECONDS = 2;
const EVENTS_SAFETY_POLL_SECONDS = 60;

export type Transport = "events" | "poll";

/** Clamp a poll-interval attribute value: default 10, minimum 2. */
export function clampPoll(raw: number | undefined): number {
  if (raw === undefined || !Number.isFinite(raw)) return DEFAULT_POLL_SECONDS;
  return Math.max(MIN_POLL_SECONDS, Math.floor(raw));
}

export interface UseDecisionsOptions {
  client: DecisionsClient;
  params?: ListParams;
  initial?: string;
  prefix?: string;
  transport?: Transport;
  pollInterval?: number;
  wsFactory?: (url: string) => WebSocket;
  wsUrl?: string;
  host?: Element | null;
  activityWindow?: ViewWindow;
}

function openHints(url: string, make: (u: string) => WebSocket, onHint: () => void, onDown: () => void): () => void {
  let ws: WebSocket;
  try { ws = make(url); } catch { onDown(); return () => undefined; }
  ws.onmessage = (ev: MessageEvent) => { if (typeof ev.data === "string" && ev.data.includes("decision")) onHint(); };
  ws.onerror = onDown;
  ws.onclose = onDown;
  return () => { ws.onmessage = null; ws.onclose = null; ws.onerror = null; ws.close(); };
}

/** All transports share one in-flight list/detail chain. */
export function useDecisions(opts: UseDecisionsOptions) {
  const { client, params, transport = "events", wsFactory, wsUrl, initial, prefix, host, activityWindow } = opts;
  const [eventsDown, setEventsDown] = useState(false);
  const paramsKey = JSON.stringify(params ?? {});
  const queue = useMemo(() => new RefreshQueue(client, JSON.parse(paramsKey) as ListParams, initial ?? null, prefix, activityWindow, host),
    [client, paramsKey, initial, prefix, activityWindow, host]);
  const state = useSyncExternalStore(queue.subscribe, queue.snapshot);
  const refresh = queue.refresh;
  const useHints = transport === "events" && !eventsDown && Boolean(wsFactory && wsUrl);
  const seconds = useHints ? EVENTS_SAFETY_POLL_SECONDS : clampPoll(opts.pollInterval);
  useEffect(() => {
    if (!state.live) return;
    const t = setInterval(refresh, seconds * 1000);
    return () => clearInterval(t);
  }, [refresh, seconds, state.live]);

  useEffect(() => {
    if (!state.live || !useHints || !wsFactory || !wsUrl) return;
    return openHints(wsUrl, wsFactory, refresh, () => setEventsDown(true));
  }, [state.live, useHints, wsFactory, wsUrl, refresh]);

  return { ...state, refresh, queue };
}
