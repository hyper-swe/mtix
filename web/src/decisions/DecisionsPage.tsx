/**
 * The app's Decisions page: it renders the same <mtix-decisions-v1> element an
 * embedding host uses (ADR-008 section 9.3), with the element defined on mount.
 * Implements MTIX-219.20 (B3).
 */
import { useNavigation } from "../contexts/NavigationContext";
import { pageBindings } from "./pageBinding";
import { useLayoutEffect, useRef } from "react";
import { defineDecisionsElement } from "../embed/decisionsElement";

export function DecisionsPage() {
  const host = useRef<HTMLElement>(null);
  const { setDecisionCount, decisionWindow } = useNavigation();
  useLayoutEffect(() => {
    const element = host.current;
    if (!element) return;
    if (setDecisionCount && decisionWindow) pageBindings.set(element, { activity: decisionWindow, count: setDecisionCount });
    defineDecisionsElement();
    return () => { pageBindings.delete(element); };
  }, [setDecisionCount, decisionWindow]);
  return <div className="p-6" data-testid="decisions-page"><mtix-decisions-v1 ref={host} api-base="" /></div>;
}
