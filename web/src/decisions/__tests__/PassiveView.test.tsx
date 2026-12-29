import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { defineDecisionsElement, TAG_NAME } from "../../embed/decisionsElement";
import { DecisionsView } from "../DecisionsView";
import { RefreshQueue } from "../refreshQueue";
import { envelope, makeCard, NOW, stubServer } from "./testkit";

const card = makeCard({ id: "a" });
const page = envelope([card], { synced_at: NOW });
const tick = async (ms = 0) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
beforeEach(() => { vi.useFakeTimers(); });
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

it.each(["inside", "expired", "unsupported"])("retains the element deadline and requires visibility: %s", async mode => {
  const s = stubServer(() => [200, page]);
  vi.stubGlobal("fetch", s.fetchImpl);
  vi.stubGlobal("IntersectionObserver", mode === "unsupported" ? undefined : class {
    constructor(private callback: (entries: { isIntersecting: boolean }[]) => void) {}
    observe() { this.callback([{ isIntersecting: true }]); }
    disconnect() {}
  });
  defineDecisionsElement();
  const host = document.createElement(TAG_NAME);
  host.setAttribute("transport", "poll");
  const attach = async () => { await act(async () => { document.body.append(host); }); };
  try {
    await attach();
    const opens = () => s.calls.filter(c => c.url.includes("activity=open")).length;
    if (mode === "unsupported") {
      await tick(22000);
      expect(s.calls).toHaveLength(1);
      expect(opens()).toBe(0);
      const root = host.shadowRoot as unknown as HTMLElement;
      const refresh = Array.from(root.querySelectorAll("button")).find(b => b.textContent === "Refresh");
      if (!refresh) throw Error("Refresh missing");
      fireEvent.click(refresh);
      await tick(22000);
      expect(s.calls).toHaveLength(2);
      expect(s.calls[1]?.url).toContain("activity=refresh");
      return;
    }
    expect(opens()).toBe(1);
    act(() => host.remove());
    await tick(mode === "inside" ? 599000 : 601000);
    await attach();
    await tick(11000);
    expect(opens()).toBe(1);
    expect(s.calls).toHaveLength(mode === "inside" ? 2 : 1);
    expect(host.shadowRoot?.textContent).toContain("Updates paused");
  } finally { act(() => host.remove()); }
});

it("clears detached write timers but reconciles uncertain submissions on resubscription", async () => {
  const s = stubServer(c => [200, c.url.endsWith("/a") ? card : page]);
  const q = new RefreshQueue({ ...s.client, answer: () => new Promise(() => {}) }, {}, "a");
  const before = vi.getTimerCount();
  const detach = q.subscribe(() => {});
  await tick();
  q.submit(q.snapshot().epoch, "a", { body: { option: "approve" }, retry: false }, () => {});
  expect(q.submission("a")?.phase).toBe("pending");
  detach();
  await tick();
  expect(vi.getTimerCount()).toBe(before);
  const finish = q.subscribe(() => {});
  try {
    await tick();
    expect(q.submission("a")?.phase).toBe("retry");
  } finally { finish(); }
});

it("ages last sync locally through errors, pause and hidden time without another request", async () => {
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
  const s = stubServer(() => [200, page]);
  const list = vi.spyOn(s.client, "list");
  render(<DecisionsView client={s.client} transport="poll" pollInterval={60} />);
  await tick();
  list.mockRejectedValue(new Error("offline"));
  await tick(121000);
  expect(screen.getByText(/last synced/)).toHaveTextContent(/2m ago/);
  await tick(480000);
  const reads = list.mock.calls.length;
  expect(screen.getByText(/last synced/)).toHaveTextContent(/10m ago/);
  hidden.mockReturnValue(true);
  fireEvent(document, new Event("visibilitychange"));
  await tick(121000);
  hidden.mockReturnValue(false);
  fireEvent(document, new Event("visibilitychange"));
  expect(screen.getByText(/last synced/)).toHaveTextContent(/12m ago/);
  expect(list.mock.calls).toHaveLength(reads);
});

it("labels only cards still waiting for this viewer in the open list", async () => {
  const answer = { id: "answer", option: null, input_value: null, note: "", channel: "web",
    decider: { id: card.to, kind: "user" } };
  const s = stubServer(() => [200, envelope([makeCard({ id: "a", short_id: "d-a", answers: [answer], refused_answers: ["answer"] }),
    makeCard({ id: "b", short_id: "d-b", answers: [answer] })])]);
  render(<DecisionsView client={s.client} />);
  await tick();
  const rows = within(screen.getByRole("list", { name: "Open decisions" })).getAllByRole("article");
  expect(rows[0]).toHaveTextContent("Waiting for your answer");
  expect(rows[1]).not.toHaveTextContent("Waiting for your answer");
});
