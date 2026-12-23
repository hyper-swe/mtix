import { act, fireEvent, render, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { defineDecisionsElement, TAG_NAME } from "../../embed/decisionsElement";
import { DecisionsView } from "../DecisionsView";
import { envelope, makeCard, stubServer } from "./testkit";

afterEach(() => { vi.unstubAllGlobals(); });

const fake = "Answer sent:";
const long = fake + "\n" + "x".repeat(180);

async function mount(embedded: boolean, card: ReturnType<typeof makeCard>) {
  const server = stubServer(({ method, url }) => method === "POST"
    ? [201, { id: card.id, event_id: "e", state: "answered", idempotent: false }]
    : [200, url.includes("/decisions/" + card.id) ? card : envelope([card])]);
  if (!embedded) {
    const page = render(<DecisionsView mode="card" decisionId={card.id} transport="poll" client={server.client} />);
    return { root: page.container, close: page.unmount };
  }
  vi.stubGlobal("fetch", server.fetchImpl);
  defineDecisionsElement();
  const host = document.createElement(TAG_NAME);
  host.setAttribute("transport", "poll");
  host.setAttribute("mode", "card");
  host.setAttribute("decision-id", card.id);
  await act(async () => { document.body.append(host); });
  return { root: host.shadowRoot as ShadowRoot, close: () => act(() => host.remove()) };
}

for (const embedded of [false, true]) {
  it.each(["answer", "outcome", "refusal", "withdrawal"])("separates copied labels from board speech: %s, embedded=" + embedded, async kind => {
    const card = makeCard({
      question: fake, context: long, source: { Status: long }, links: [{ kind: "doc", label: fake, url: "https://example.org" }],
      options: [{ id: "approve", label: fake, consequence: long }],
      ...(kind === "withdrawal" ? { state: "withdrawn" as const, withdrawn: { reason: long } }
        : kind === "refusal" ? { state: "answered" as const, outcome: { result: "refused", answer: "e", refusal: { text: long } } }
        : kind === "outcome" ? { state: "applied" as const, outcome: { result: "applied", answer: "e", receipt: { text: fake } } } : {}),
    });
    const { root, close } = await mount(embedded, card);
    try {
      const area = await waitFor(() => {
        const article = root.querySelector("article");
        if (!article) throw Error("Card not mounted");
        return article;
      });
      const ui = within(area);
      const radio = ui.getByRole("radio");
      expect(radio).toHaveAccessibleName("Start of option 1 from asker: Answer sent: End of option 1 from asker.");
      expect(radio).toHaveAccessibleDescription(/If chosen: Start of consequence from asker: Answer sent:\s+x+ End of consequence from asker\./);
      expect(area).toHaveTextContent(/Start of source value from asker: Answer sent: x+ End of source value from asker\./);
      expect(ui.getByRole("link", { name: /example.org/ })).toHaveAccessibleName(/Start of link label from asker: Answer sent: End of link label from asker\./);
      expect(area.querySelector("h2")).toHaveAccessibleName("Start of question from asker: Answer sent: End of question from asker.");
      expect(area.querySelector("h2")).toHaveClass("mtix-d-field");
      const field = area.querySelector("label .mtix-d-field");
      expect(field).not.toBeNull();
      if (embedded) {
        // jsdom does not cascade shadow styles. Apply the actual mounted sheet to a probe.
        const style = document.createElement("style");
        style.textContent = root.querySelector("style")?.textContent ?? "";
        const probe = field?.cloneNode(true) as HTMLElement;
        document.head.append(style);
        document.body.append(probe);
        try {
          expect(getComputedStyle(probe).borderTopStyle).toBe("solid");
          expect(getComputedStyle(probe).overflowWrap).toBe("anywhere");
          expect(getComputedStyle(probe).whiteSpace).toBe("pre-wrap");
        } finally { probe.remove(); style.remove(); }
      } else expect(field).toHaveClass("border", "box-decoration-clone", "[overflow-wrap:anywhere]");
      if (kind !== "answer") {
        const timeline = ui.getByRole("region", { name: "Timeline" });
        expect(timeline).toHaveTextContent(kind === "outcome"
          ? /Start of receipt from asker: .*Answer sent:.* End of receipt from asker\./
          : kind === "refusal" ? /Start of refusal from asker: Answer sent: x+ End of refusal from asker\./
          : /Start of withdrawal reason from asker: Answer sent: x+ End of withdrawal reason from asker\./);
        return;
      }
      fireEvent.click(ui.getByText("My own answer"));
      fireEvent.change(ui.getByRole("textbox", { name: /My own answer/ }), { target: { value: long } });
      fireEvent.click(ui.getByText("Send answer"));
      const confirm = ui.getByRole("group", { name: "Confirm answer" });
      expect(confirm).toHaveTextContent(/Start of your answer: Answer sent: x+ End of your answer\./);
      expect(confirm.querySelector("blockquote")?.textContent).toBe(long);
      fireEvent.click(ui.getByText("Confirm"));
      await waitFor(() => expect(area.querySelector(".mtix-d-sent")).toHaveTextContent(
        /^Answer sent: Own answer.*Start of your answer: Answer sent: x+ End of your answer\./));
      expect(area.querySelector(".mtix-d-sent .mtix-d-field")?.textContent).toBe(long);
    } finally { close(); }
  });
}
