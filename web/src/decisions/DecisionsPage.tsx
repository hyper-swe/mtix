import { useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { useNavigation } from "../contexts/NavigationContext";
import { observeAddress, validDecisionId, visitDecision } from "./address";
import { DecisionsApp } from "./DecisionsApp";
import { pageBindings } from "./pageBinding";

// Bind before mounting the client so its first read belongs to this visit.
export function DecisionsPage() {
  const path = useSyncExternalStore(observeAddress, () => location.pathname);
  const historyPage = path === "/decisions/history";
  const id = historyPage || path === "/decisions" || path === "/decisions/" ? null : path.slice("/decisions/".length);
  const root = useRef<HTMLDivElement>(null);
  const [host, setHost] = useState<HTMLDivElement | null>(null);
  const { setDecisionCount, decisionWindow, linkDropped } = useNavigation();
  useLayoutEffect(() => {
    const element = root.current;
    if (!element) return;
    const previous = document.title;
    document.title = "Decisions Board";
    if (setDecisionCount && decisionWindow) pageBindings.set(element, { activity: decisionWindow, count: setDecisionCount });
    setHost(element);
    return () => {
      pageBindings.delete(element);
      document.title = previous;
    };
  }, [setDecisionCount, decisionWindow]);
  return <div ref={root} data-decisions-scroll="" data-testid="decisions-page"
    className="h-full min-w-0 overflow-auto bg-[var(--color-bg)] text-sm text-[var(--color-text-primary)] [overflow-wrap:anywhere]
      [&_button]:min-h-7 [&_button]:rounded-md [&_button]:border [&_button]:border-[var(--color-border)] [&_button]:px-2.5 [&_button]:py-1 [&_button]:text-xs [&_button]:font-medium
      [&_button:hover]:bg-[var(--color-hover)] [&_button[aria-disabled=true]]:cursor-not-allowed
      [&_:focus-visible]:outline-2 [&_:focus-visible]:outline-[var(--color-accent)] [&_:focus-visible]:-outline-offset-2
      [&_pre]:max-w-full [&_pre]:overflow-x-auto [&_a]:max-w-full [&_a]:underline [&_a]:inline-block [&_a]:min-h-6 [&_input]:accent-[var(--color-accent)]
      [&_[role=alert]]:bg-[var(--color-status-blocked-bg)] [&_[role=alert]]:p-3">
    {host && (id !== null && !validDecisionId(id) ? <section className="p-4">
      <h1 className="font-semibold">Decisions Board</h1>
      <p role="alert">Decision not on this board.</p>
      <button type="button" onClick={() => visitDecision(null)}>Back to list</button>
    </section> : <DecisionsApp historyPage={historyPage} announcedError={linkDropped} addressId={id} host={host} activityWindow={decisionWindow} transport="events" mode="list" />)}
  </div>;
}
