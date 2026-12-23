import { act, fireEvent, render, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { NavigationProvider } from "../../contexts/NavigationContext";
import { defineDecisionsElement, TAG_NAME } from "../../embed/decisionsElement";
import { DecisionsPage } from "../DecisionsPage";
import { makeCard, envelope, stubServer } from "./testkit";

const cases = [
  { name: "Acknowledge", route: "ack-closed", before: ["closed_without_your_answer", "needs_attention"],
    after: ["needs_attention"], target: "Acknowledge attention" },
  { name: "Acknowledge attention", route: "ack-attention", before: ["needs_attention"],
    after: [], target: "Set aside" },
  { name: "Set aside", route: "set-aside", before: ["needs_attention"],
    after: ["needs_attention", "set_aside"], target: "Acknowledge attention" },
  { name: "Set aside", route: "set-aside", before: [], after: ["set_aside"], target: "heading" },
  { name: "poll", route: "", before: [], after: [], target: "heading" },
];

const tick = async (ms = 0) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
function widget(id: string) {
  const host = document.createElement(TAG_NAME);
  host.setAttribute("transport", "poll");
  host.setAttribute("mode", "card");
  host.setAttribute("decision-id", id);
  return host;
}

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  history.replaceState(null, "", "/");
});

for (const surface of ["page", "element"]) {
  for (const owner of ["card", "editor", "second element"]) {
    const scenarios = owner !== "card" ? cases : [...cases,
      { name: "Confirm", route: "answers", before: [], after: [], target: "Send answer" },
      { name: "Cancel", route: "", before: [], after: [], target: "Send answer" },
    ];
    const titled = scenarios.map(item => ({
      ...item,
      removed: item.name === "poll" ? "poll reports withdrawal and removes the Note field"
        : item.name === "Set aside" ? "Set aside removed " + (item.before.length ? "with attention pending" : "without attention pending")
        : item.name + " removed",
    }));
    const focus = owner === "card" ? "moves focus to $target" : "keeps focus in the " + owner;
    it.each(titled)(surface + ": $removed, " + focus, async item => {
      vi.useFakeTimers();
      vi.stubGlobal("WebSocket", undefined);
      vi.stubGlobal("IntersectionObserver", class {
        constructor(private notify: (entries: { isIntersecting: boolean }[]) => void) {}
        observe() { this.notify([{ isIntersecting: true }]); }
        disconnect() {}
      });
      const initial = makeCard({ id: "first", state: item.route === "ack-closed" ? "withdrawn" : "open", view_flags: item.before });
      const reviewing = item.target === "Send answer";
      const answer = { id: "sent", option: "approve", answer_form: "option" as const, note: "", input_value: null,
        decider: { id: initial.to, kind: "user" }, channel: "web", at: "2026-10-30T09:15:12Z" };
      const updated = reviewing ? {
        ...initial, state: "answered" as const, effective_answer: answer, agreeing_answers: [answer.id],
        answers: [{ ...answer, status: "agreeing" as const }],
        timeline: [...initial.timeline, { event_id: answer.id, author: initial.to, kind: "answer", at: answer.at }],
      } : { ...initial, state: item.name === "poll" ? "withdrawn" as const : initial.state, view_flags: item.after };
      const other = makeCard({ id: "second", short_id: "d-second" });
      let changed = false;
      const server = stubServer(({ method, url }) => {
        if (method === "POST") {
          changed = true;
          return reviewing ? [201, { id: initial.id, event_id: "sent", state: "answered", idempotent: false }] : [200, {}];
        }
        const first = changed ? updated : initial;
        return [200, url.endsWith("/first") ? first : url.endsWith("/second") ? other : envelope([first, other])];
      });
      vi.stubGlobal("fetch", server.fetchImpl);
      defineDecisionsElement();
      const second = widget(other.id);
      const editor = document.createElement("input");
      const host = widget(initial.id);
      history.replaceState(null, "", "/decisions/first");
      const page = surface === "page" ? render(<NavigationProvider><DecisionsPage /></NavigationProvider>) : null;
      try {
        act(() => {
          document.body.append(editor, second);
          if (!page) document.body.append(host);
        });
        await tick();
        const root = page?.container ?? host.shadowRoot;
        const article = root?.querySelector("article");
        const otherEditor = second.shadowRoot?.querySelector("textarea");
        if (!article || !otherEditor) throw Error("Expected both decision cards to load");
        const ui = within(article);
        const active = () => (article.getRootNode() as Document | ShadowRoot).activeElement;
        if (reviewing) {
          fireEvent.click(ui.getAllByRole("radio")[0] as HTMLElement);
          const send = ui.getByRole("button", { name: "Send answer" });
          send.focus();
          fireEvent.click(send, { detail: 0 });
          expect(send.isConnected).toBe(false);
          expect(active()).toBe(ui.getByRole("button", { name: "Confirm" }));
        }
        const control = item.route || reviewing ? ui.getByRole("button", { name: item.name }) : ui.getByRole("textbox", { name: /Note/ });
        control.focus();
        expect(active()).toBe(control);
        if (item.route || reviewing) fireEvent.click(control, { detail: 0 });
        else changed = true;
        // Leave after activation, before the successful response can remove the button.
        if (owner === "editor") editor.focus();
        if (owner === "second element") otherEditor.focus();
        await tick(item.name === "poll" ? 10100 : 0);
        expect(server.calls.filter(c => c.method === "POST").map(c => c.url)).toEqual(
          item.route ? ["/api/v1/decisions/first/" + item.route] : []);
        expect(control.isConnected).toBe(false);
        expect(article.isConnected).toBe(true);
        if (item.name === "Confirm") expect(ui.getByText(/^Answer sent:/)).toBeVisible();
        if (owner === "editor") expect(editor).toHaveFocus();
        else if (owner === "second element") expect(second.shadowRoot?.activeElement).toBe(otherEditor);
        else expect(active()).toBe(item.target === "heading" ? ui.getByRole("heading", { level: 2 })
          : ui.getByRole("button", { name: item.target }));
      } finally {
        page?.unmount();
        act(() => { host.remove(); second.remove(); editor.remove(); });
      }
    });
  }
}
