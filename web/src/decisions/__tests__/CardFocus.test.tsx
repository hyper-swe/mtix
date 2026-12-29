import { fireEvent, render, waitFor, within } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { CardDetail } from "../CardDetail";
import { makeCard, stubServer } from "./testkit";

for (const embedded of [false, true]) {
  for (const outside of ["none", "editor", "second widget"]) {
    it.each(["Set aside", "Acknowledge", "poll"])(
      `recovers after %s (shadow: ${embedded}, outside: ${outside})`, async action => {
        const host = document.createElement("div");
        const other = document.createElement("div");
        document.body.append(host, other);
        const root = embedded ? host.attachShadow({ mode: "open" }) : host;
        const container = document.createElement("div");
        root.append(container);
        const editor = document.createElement("input");
        (outside === "second widget" ? other.attachShadow({ mode: "open" }) : other).append(editor);
        const ack = action === "Acknowledge";
        const card = makeCard(ack ? { state: "applied", view_flags: ["closed_without_your_answer", "needs_attention"] } : {});
        const props = { client: stubServer(() => [200, {}]).client, viewerId: card.to, postAnswer: vi.fn(),
          onRefresh: vi.fn(), blocked: false, writable: () => true, submission: undefined, canRetry: false };
        const view = render(<CardDetail {...props} card={card} />, { container });
        try {
          const local = within(container);
          const control = action === "poll" ? local.getByRole("textbox", { name: /Note/ })
            : local.getByRole("button", { name: action });
          control.focus();
          if (action !== "poll") {
            fireEvent.click(control);
            await waitFor(() => expect(props.onRefresh).toHaveBeenCalled());
          }
          if (outside !== "none") editor.focus();
          const next = action === "Set aside" ? makeCard({ view_flags: ["set_aside"] })
            : makeCard({ state: "applied", view_flags: ack ? ["needs_attention"] : [] });
          view.rerender(<CardDetail {...props} card={next} />);
          expect(control.isConnected).toBe(false);
          const target = outside !== "none" ? editor : ack ? local.getByRole("button", { name: "Acknowledge attention" })
            : local.getByRole("heading", { level: 2 });
          expect((target.getRootNode() as Document | ShadowRoot).activeElement).toBe(target);
        } finally {
          view.unmount();
          host.remove();
          other.remove();
        }
      },
    );
  }
}

it.each(["removed", "blurred", "retained"])("checks focus in the same shadow tree before refresh: %s", mode => {
  const host = document.createElement("div");
  document.body.append(host);
  const tree = host.attachShadow({ mode: "open" });
  const container = document.createElement("div");
  tree.append(container);
  const props = { client: stubServer(() => [200, {}]).client, viewerId: makeCard().to, postAnswer: vi.fn(),
    onRefresh: vi.fn(), onBack: vi.fn(), blocked: false, writable: () => true, submission: undefined, canRetry: false };
  const view = render(<CardDetail {...props} card={makeCard()} />, { container });
  try {
    const local = within(container);
    const note = local.getByRole("textbox", { name: /Note/ }) as HTMLTextAreaElement;
    if (mode !== "blurred") local.getByRole("button", { name: "Back to list" }).focus();
    note.focus();
    fireEvent.change(note, { target: { value: "draft" } });
    note.setSelectionRange(1, 3);
    if (mode === "blurred") note.blur();
    view.rerender(<CardDetail {...props} card={makeCard({ state: mode === "retained" ? "open" : "applied" })} />);
    if (mode === "retained") {
      expect(tree.activeElement).toBe(note);
      expect([note.selectionStart, note.selectionEnd]).toEqual([1, 3]);
    } else if (mode === "blurred") expect(tree.activeElement).toBeNull();
    else expect(tree.activeElement).toBe(local.getByRole("heading", { level: 2 }));
  } finally {
    view.unmount();
    host.remove();
  }
});
