/**
 * <mtix-decisions-v1>: the embeddable Decisions element (ADR-008 section 9.3).
 * Shadow DOM, a guarded define, attributes api-base, filter-to,
 * filter-key-prefix, mode, decision-id, transport and poll-interval, and DOM
 * events mtix-decision-open and mtix-decision-answered carrying ids only.
 * React renders into the shadow root through JSX (style and app together).
 * Shadow DOM is not a security boundary. Implements MTIX-219.20 (B3).
 */
import { createRoot, type Root } from "react-dom/client";
import { noteDecisionBundle } from "../decisions/sessionStore";
import { DecisionsApp } from "../decisions/DecisionsApp";
import { DECISIONS_CSS } from "../decisions/styles";
import { clampPoll, type Transport } from "../decisions/useDecisions";

export const TAG_NAME = "mtix-decisions-v1";
const ATTRS = ["api-base", "filter-to", "filter-key-prefix", "mode", "decision-id", "transport", "poll-interval"];

export class MtixDecisionsElement extends HTMLElement {
  static get observedAttributes(): string[] { return ATTRS; }
  private root: Root | null = null;
  // The element, not its temporary React root, owns the activity lifetime.
  private readonly activityWindow = {};

  connectedCallback(): void {
    if (!this.root) {
      const shadow = this.shadowRoot ?? this.attachShadow({ mode: "open" });
      this.root = createRoot(shadow);
    }
    this.render();
  }

  disconnectedCallback(): void {
    this.root?.unmount();
    this.root = null;
  }

  attributeChangedCallback(): void { if (this.root) this.render(); }

  private emit(name: string, id: string): void {
    this.dispatchEvent(new CustomEvent(name, { detail: { id }, bubbles: true, composed: true }));
  }

  private render(): void {
    const poll = this.getAttribute("poll-interval");
    const transport: Transport = this.getAttribute("transport") === "poll" ? "poll" : "events";
    this.root?.render(
      <>
        <style>{DECISIONS_CSS}</style>
        <DecisionsApp
          host={this}
          activityWindow={this.activityWindow}
          apiBase={this.getAttribute("api-base") ?? ""}
          filterTo={this.getAttribute("filter-to") ?? undefined}
          filterKeyPrefix={this.getAttribute("filter-key-prefix") ?? undefined}
          mode={this.getAttribute("mode") === "card" ? "card" : "list"}
          decisionId={this.getAttribute("decision-id") ?? undefined}
          transport={transport}
          pollInterval={poll === null ? undefined : clampPoll(Number(poll))}
          onOpen={(id: string) => this.emit("mtix-decision-open", id)}
          onAnswered={(id: string) => this.emit("mtix-decision-answered", id)}
        />
      </>,
    );
  }
}

/** Register the element once; a second bundle on the same page must not throw. */
export function defineDecisionsElement(registry: CustomElementRegistry = customElements): void {
  noteDecisionBundle(document);
  if (!registry.get(TAG_NAME)) registry.define(TAG_NAME, MtixDecisionsElement);
}
