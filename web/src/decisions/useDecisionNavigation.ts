import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createDecisionsClient } from "./api";
import { needsYourAnswer } from "./grouping";
import { isBoardPath, rememberGuestCard } from "./address";
import { documentSessions } from "./sessionStore";
import type { DecisionCard } from "./types";

export function useDecisionNavigation(onPage: boolean) {
  const [available, setAvailable] = useState<boolean>();
  const decisionsAvailable = available === true;
  const [linkDropped, setLinkDropped] = useState("");
  const sessions = documentSessions(document);
  const decisionWindow = useMemo(() => onPage ? {} : undefined, [onPage]);
  const mounted = useRef(false);
  useLayoutEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      // Strict mode immediately reinstalls effects on the same navigation.
      sessions.disposeRoute(() => mounted.current);
    };
  }, [sessions]);
  useLayoutEffect(() => {
    const enter = () => {
      if (isBoardPath(location.pathname) && /(?:^#|&)token=/.test(location.hash)) setLinkDropped("");
      sessions.enterRoute(available, setLinkDropped);
    };
    const pop = () => {
      sessions.dropRoute();
      enter();
    };
    enter();
    window.addEventListener("popstate", pop, true);
    window.addEventListener("hashchange", enter, true);
    window.addEventListener("pagehide", sessions.leavePage);
    return () => {
      window.removeEventListener("popstate", pop, true);
      window.removeEventListener("hashchange", enter, true);
      window.removeEventListener("pagehide", sessions.leavePage);
    };
  }, [sessions, available]);
  useLayoutEffect(() => {
    if (!onPage) {
      sessions.dropRoute();
      if (!isBoardPath(location.pathname)) rememberGuestCard();
    }
  }, [sessions, onPage]);
  const [decisionCount, setDecisionCount] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    const probe = () => {
      if (document.hidden) return;
      document.removeEventListener("visibilitychange", probe);
      timer = setTimeout(() => {
        controller.abort();
        setAvailable(false);
      }, 30_000);
      void fetch("/api/v1/decisions", { signal: controller.signal, redirect: "error" })
        .then(response => {
          if (!controller.signal.aborted) setAvailable(response.status === 200);
        })
        .catch(() => { if (!controller.signal.aborted) setAvailable(false); })
        .finally(() => clearTimeout(timer));
    };
    document.addEventListener("visibilitychange", probe);
    probe();
    return () => {
      document.removeEventListener("visibilitychange", probe);
      clearTimeout(timer);
      controller.abort();
    };
  }, []);

  useDecisionBadge(decisionsAvailable && !onPage ? setDecisionCount : undefined);
  return { decisionWindow, linkDropped, decisionsAvailable, decisionCount, setDecisionCount };
}

export function useDecisionBadge(setDecisionCount?: (count: number) => void) {
  // On /decisions reuse the full, viewer-checked list. Elsewhere do a
  // plain read on show only, never opening a session or marking activity.
  useEffect(() => {
    if (!setDecisionCount) return;
    let controller: AbortController | undefined;
    const read = async (signal: AbortSignal) => {
      const sessions = documentSessions(document);
      if (!sessions.canReadBadge("")) return;
      const client = createDecisionsClient();
      const session = client.sessionId?.();
      const cards = new Map<string, DecisionCard>();
      const seen = new Set<string>();
      let cursor = "";
      let viewer: string | undefined;
      do {
        if (seen.has(cursor)) return;
        seen.add(cursor);
        const page = await client.list({ cursor }, signal);
        if (signal.aborted || document.hidden || session !== client.sessionId?.() || !sessions.canReadBadge("")) return;
        if (!page.viewer?.id || (viewer && viewer !== page.viewer.id)) return;
        viewer = page.viewer.id;
        for (const card of page.items) cards.set(card.id, card);
        cursor = page.next_cursor ?? "";
      } while (cursor);
      setDecisionCount(needsYourAnswer([...cards.values()], viewer));
    };
    const show = () => {
      controller?.abort();
      setDecisionCount(0);
      if (document.hidden) return;
      controller = new AbortController();
      void read(controller.signal).catch(() => { /* An unavailable count is not a zero. */ });
    };
    document.addEventListener("visibilitychange", show);
    show();
    return () => {
      document.removeEventListener("visibilitychange", show);
      controller?.abort();
    };
  }, [setDecisionCount]);
}
