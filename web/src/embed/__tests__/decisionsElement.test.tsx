/** The <mtix-decisions-v1> element contract (ADR-008 9.3): MTIX-219.20 acceptance 2. */
import { act, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TAG_NAME, defineDecisionsElement } from "../decisionsElement";
import { envelope, makeCard } from "../../decisions/__tests__/testkit";

const card = makeCard();

beforeEach(() => {
  defineDecisionsElement();
  vi.stubGlobal("fetch", vi.fn(async (url: string) => new Response(JSON.stringify(/decisions$|\?/.test(String(url)) ? envelope([card]) : card), { status: 200 })));
});
afterEach(() => { vi.unstubAllGlobals(); document.body.innerHTML = ""; });

const mount = (attrs: Record<string, string>) => {
  const el = document.createElement(TAG_NAME);
  Object.entries(attrs).forEach(([k, v]) => el.setAttribute(k, v));
  document.body.append(el);
  return el;
};

describe("<mtix-decisions-v1>", () => {
  it("guards define so a second bundle does not throw", () => {
    expect(() => defineDecisionsElement()).not.toThrow();
    expect(customElements.get(TAG_NAME)).toBeDefined();
  });

  it("renders the list inside a shadow root, with its own style and api-base applied", async () => {
    vi.stubGlobal("IntersectionObserver", class {
      constructor(private callback: (entries: { isIntersecting: boolean }[]) => void) {}
      observe() { this.callback([{ isIntersecting: true }]); }
      disconnect() {}
    });
    const el = mount({ "api-base": "/hs/mtix", transport: "poll", "filter-to": "founder" });
    await waitFor(() => expect(el.shadowRoot?.textContent).toContain("Merge the run for MTIX-187.4 into main?"));
    expect(el.shadowRoot?.querySelector("style")?.textContent).toContain("--mtix-fg");
    expect(document.body.textContent).not.toContain("Merge the run");
    const url = String((fetch as unknown as { mock: { calls: string[][] } }).mock.calls[0]?.[0]);
    expect(url).toBe("/hs/mtix/api/v1/decisions?to=founder&activity=open");
  });

  it("emits mtix-decision-open with the id only, composed across the shadow boundary", async () => {
    const el = mount({ transport: "poll" });
    const seen: CustomEvent[] = [];
    document.addEventListener("mtix-decision-open", (e) => seen.push(e as CustomEvent));
    await waitFor(() => expect(el.shadowRoot?.querySelector("button")).not.toBeNull());
    (el.shadowRoot?.querySelector("article button") as HTMLButtonElement).click();
    expect(seen).toHaveLength(1);
    expect(seen[0]?.detail).toEqual({ id: card.id });
  });

  it("renders a single card in mode=card with decision-id", async () => {
    const el = mount({ mode: "card", "decision-id": card.id, transport: "poll" });
    await waitFor(() => expect(el.shadowRoot?.querySelector("form[aria-label='Answer']")).not.toBeNull());
    expect(el.shadowRoot?.textContent).not.toContain("Back to list");
  });

  it("re-renders on attribute change and unmounts cleanly when removed", async () => {
    const el = mount({ transport: "poll", "filter-key-prefix": "nomatch-" });
    await waitFor(() => expect(el.shadowRoot?.textContent).toContain("No open decisions"));
    el.setAttribute("filter-key-prefix", "");
    await waitFor(() => expect(el.shadowRoot?.textContent).toContain("Merge the run"));
    expect(() => el.remove()).not.toThrow();
  });
});

it("resets selection on decision-id changes and ignores late data from another api-base", async () => {
  const second = makeCard({ id: "b", question: "Second?" });
  const pending: Array<() => void> = [];
  vi.stubGlobal("fetch", async (url: string) => {
    if (url.startsWith("/slow/")) await new Promise<void>(resolve => { pending.push(resolve); });
    const current = url.startsWith("/new/") ? { ...second, question: "New?" } : second;
    return Response.json(url.split("?")[0]?.endsWith("/decisions") ? envelope([card, current]) : url.endsWith("/b") ? current : card);
  });
  const el = mount({ mode: "card", "decision-id": card.id, transport: "poll" });
  const question = () => el.shadowRoot?.querySelector("h2")?.textContent;
  await waitFor(() => expect(question()).toBe(card.question));
  el.setAttribute("decision-id", "b");
  await waitFor(() => expect(question()).toBe("Second?"));
  el.setAttribute("api-base", "/slow");
  await waitFor(() => expect(pending.length).toBeGreaterThan(0));
  expect(question()).toBeUndefined();
  el.setAttribute("api-base", "/new");
  await waitFor(() => expect(question()).toBe("New?"));
  await act(async () => { pending.forEach(resolve => resolve()); });
  expect(question()).toBe("New?");
});

it("keeps shortcuts inside the focused element and ignores typing", async () => {
  const el = mount({ mode: "card", "decision-id": card.id, transport: "poll" });
  const key = () => new KeyboardEvent("keydown", { key: "1", bubbles: true, composed: true });
  await waitFor(() => expect(el.shadowRoot?.querySelector("textarea")).toBeTruthy());
  const note = el.shadowRoot?.querySelector("textarea") as HTMLTextAreaElement;
  const radio = el.shadowRoot?.querySelector("input[type=radio]") as HTMLInputElement;
  document.body.dispatchEvent(key());
  note.focus();
  note.dispatchEvent(key());
  expect(radio.checked).toBe(false);
  radio.focus();
  radio.dispatchEvent(key());
  await waitFor(() => expect(radio.checked).toBe(true));
});

it("does not take focus when multiple embedded cards load", async () => {
  const editor = document.createElement("textarea");
  document.body.append(editor);
  editor.focus();
  const attrs = { mode: "card", "decision-id": card.id, transport: "poll" };
  const roots = [mount(attrs), mount(attrs)];
  for (const el of roots) await waitFor(() => expect(el.shadowRoot?.querySelector("form")).toBeTruthy());
  expect(document.activeElement).toBe(editor);
});

it("contains composing and modified editor events before the surrounding page handles them", async () => {
  const el = mount({ mode: "card", "decision-id": card.id, transport: "poll" });
  await waitFor(() => expect(el.shadowRoot?.querySelector("textarea")).toBeTruthy());
  const note = el.shadowRoot?.querySelector("textarea") as HTMLTextAreaElement;
  (el.shadowRoot?.querySelector("input[type=radio]") as HTMLInputElement).click();
  await waitFor(() => expect(el.shadowRoot?.querySelector("button[aria-disabled=false]")).toBeTruthy());
  note.focus();
  const outer = vi.fn();
  const types = ["keydown", "keypress", "keyup"];
  types.forEach(type => window.addEventListener(type, outer));
  try {
    for (const type of types) {
      for (const key of ["c", "[", "Enter", "k"]) {
        note.dispatchEvent(new KeyboardEvent(type, { key, bubbles: true, composed: true, cancelable: true,
          ctrlKey: key === "Enter" || key === "k", isComposing: true }));
      }
    }
    await new Promise(resolve => setTimeout(resolve, 0));
    expect(outer).not.toHaveBeenCalled();
    note.dispatchEvent(new KeyboardEvent("keydown", { key: "k", ctrlKey: true, composed: true, bubbles: true }));
    expect(outer).toHaveBeenCalledTimes(1);
    expect(el.shadowRoot?.querySelector('[aria-label="Confirm answer"]')).toBeNull();
    expect(el.shadowRoot?.activeElement).toBe(note);
  } finally { types.forEach(type => window.removeEventListener(type, outer)); }
});

it("focuses the selected card, failed action and originating row inside the shadow root", async () => {
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => init.method === "POST"
    ? Response.json({ error: { code: "DECISION_CLOSED", message: "Not available" } }, { status: 409 })
    : Response.json(url.split("?")[0]?.endsWith("/decisions") ? envelope([card]) : card));
  const el = mount({ transport: "poll" });
  const root = el.shadowRoot as ShadowRoot;
  const find = (label: string) => Array.from(root.querySelectorAll("button")).find(b => b.textContent === label);
  await waitFor(() => expect(find("Open " + card.short_id)).toBeTruthy());
  find("Open " + card.short_id)?.focus();
  find("Open " + card.short_id)?.click();
  await waitFor(() => expect(root.activeElement?.tagName).toBe("H2"));
  within(root.querySelector("article") as HTMLElement).getByRole("button", { name: "Set aside" }).click();
  await waitFor(() => expect(root.activeElement).toHaveTextContent("Not available"));
  find("Back to list")?.click();
  await waitFor(() => expect(root.activeElement?.tagName).toBe("ARTICLE"));
});

it.each(["", "/other"])("leaves address links to the page, even after remount: %s", async base => {
  const original = location.href, state = history.state;
  const hash = "#token=sample_embed_link_01&keep=1";
  const posts: string[] = [];
  vi.stubGlobal("fetch", async (url: string) => {
    if (url.endsWith("/session")) posts.push(url);
    return Response.json(envelope([card]));
  });
  try {
    history.replaceState(null, "", "/decisions" + hash);
    for (let i = 0; i < 2; i++) {
      const el = mount({ "api-base": base, transport: "poll" });
      await waitFor(() => expect(el.shadowRoot?.querySelector("article")).toBeTruthy());
      expect(posts).toEqual([]);
      expect(location.hash).toBe(hash);
      el.remove();
    }
  } finally { history.replaceState(state, "", original); }
});

const cardAttrs = { mode: "card", "decision-id": card.id, transport: "poll" };
async function embeddedCard() {
  const root = mount(cardAttrs).shadowRoot as ShadowRoot;
  await waitFor(() => expect(root.querySelector("textarea")).toBeTruthy());
  return { root, ui: within(root.querySelector("article") as HTMLElement) };
}

it.each(["ctrlKey", "metaKey"])("contains the entire %s review chord across focus transfer", async modifier => {
  const { root, ui } = await embeddedCard();
  (root.querySelector("input[type=radio]") as HTMLInputElement).click();
  await waitFor(() => expect(ui.getByRole("button", { name: "Send answer" })).toHaveAttribute("aria-disabled", "false"));
  const note = ui.getByRole("textbox");
  note.focus();
  const outer = vi.fn();
  const types = ["keydown", "keypress", "keyup"];
  types.forEach(type => window.addEventListener(type, outer));
  const key = (type: string, value: string) => new KeyboardEvent(type,
    { key: value, [modifier]: true, bubbles: true, composed: true, cancelable: true });
  try {
    note.dispatchEvent(key("keydown", "Enter"));
    const confirm = await ui.findByRole("button", { name: "Confirm" });
    expect(root.activeElement).toBe(confirm);
    confirm.dispatchEvent(key("keypress", "Enter"));
    confirm.dispatchEvent(key("keyup", "Enter"));
    expect(outer).not.toHaveBeenCalled();
    note.dispatchEvent(key("keydown", "k"));
    expect(outer).toHaveBeenCalledTimes(1);
  } finally { types.forEach(type => window.removeEventListener(type, outer)); }
});

it.each(["host", "host after Confirm", "second"])("announces late refusal without leaving the %s editor", async path => {
  let finish = () => {};
  const pending = new Promise<void>(resolve => { finish = resolve; });
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    if (init.method !== "POST") return Response.json(url.split("?")[0]?.endsWith("/decisions") ? envelope([card]) : card);
    await pending;
    return Response.json({ error: { code: "DECISION_CLOSED", message: "Not available" } }, { status: 409 });
  });
  const { ui } = await embeddedCard();
  const second = path === "second" ? await embeddedCard() : null;
  const editor = second?.ui.getByRole("textbox") ?? document.createElement("textarea");
  if (!second) document.body.append(editor);
  if (path !== "host") {
    (ui.getAllByRole("radio")[0] as HTMLElement).click();
    const send = ui.getByRole("button", { name: "Send answer" });
    await waitFor(() => expect(send).toHaveAttribute("aria-disabled", "false"));
    send.click();
    (await ui.findByRole("button", { name: "Confirm" })).click();
  } else {
    const aside = ui.getByRole("button", { name: "Set aside" });
    aside.focus();
    aside.click();
  }
  editor.focus();
  finish();
  expect(await ui.findByRole("alert")).toHaveTextContent("Not available");
  expect((second?.root ?? document).activeElement).toBe(editor);
});

it("leaves external focus alone when a chosen shadow card loads late", async () => {
  let finish = () => {};
  const pending = new Promise<void>(resolve => { finish = resolve; });
  vi.stubGlobal("fetch", async (url: string) => {
    if (url.split("?")[0]?.endsWith("/decisions")) return Response.json(envelope([card]));
    await pending;
    return Response.json(card);
  });
  const root = mount({ transport: "poll" }).shadowRoot as ShadowRoot;
  await waitFor(() => expect(root.querySelector("article button")).toBeTruthy());
  (root.querySelector("article button") as HTMLButtonElement).click();
  await waitFor(() => expect(root.textContent).toContain("Loading decision"));
  const host = document.createElement("textarea");
  document.body.append(host);
  host.focus();
  finish();
  await waitFor(() => expect(root.querySelector("form")).toBeTruthy());
  expect(document.activeElement).toBe(host);
});
