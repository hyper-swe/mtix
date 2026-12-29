import { StrictMode } from "react";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { defineDecisionsElement, TAG_NAME } from "../../embed/decisionsElement";
import { DecisionsView } from "../DecisionsView";
import { envelope, makeCard, NOW, stubServer, type Call } from "./testkit";

const card = makeCard({ id: "a" });
const page = envelope([card], { synced_at: NOW });
const tick = async (ms = 0) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
const activity = (calls: Call[]) => calls.flatMap(c => new URL(c.url, "https://board.test").searchParams.getAll("activity"));
beforeEach(() => { vi.useFakeTimers(); });
afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); vi.useRealTimers(); });

it("shares one list validator across open, plain 304 polls and explicit refresh", async () => {
  const s = stubServer(c => c.headers["If-None-Match"] ? [304, null] : [200, page, { ETag: "v1" }]);
  render(<DecisionsView client={s.client} filterTo="user-1" transport="poll" />);
  await tick(9999);
  expect(s.calls).toHaveLength(1);
  await tick(1);
  expect(s.calls[1]?.url).toBe("/api/v1/decisions?to=user-1");
  expect(s.calls[1]?.headers["If-None-Match"]).toBe("v1");
  expect(screen.getByText(card.question ?? "")).toBeVisible();
  expect(activity(s.calls)).toEqual(["open"]);
  fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
  await tick();
  expect(activity(s.calls)).toEqual(["open", "refresh"]);
  expect(s.calls[2]?.headers["If-None-Match"]).toBe("v1");
});

it("expires despite hints and late tab restoration; refresh alone resumes polling", async () => {
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
  const s = stubServer(() => [200, page]);
  const ws = { close: vi.fn(), onmessage: null } as unknown as WebSocket;
  render(<DecisionsView client={s.client} wsFactory={() => ws} wsUrl="wss://board.test/ws/events" />);
  await tick(590000);
  const before = s.calls.length;
  ws.onmessage?.(new MessageEvent("message", { data: "decision.raised" }));
  await tick();
  expect(s.calls).toHaveLength(before + 1);
  hidden.mockReturnValue(true);
  fireEvent(document, new Event("visibilitychange"));
  await tick(11000);
  hidden.mockReturnValue(false);
  fireEvent(document, new Event("visibilitychange"));
  await tick(61000);
  expect(s.calls).toHaveLength(before + 1);
  expect(screen.getByText(/Updates paused/)).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
  await tick(61000);
  expect(activity(s.calls)).toEqual(["open", "refresh"]);
  expect(s.calls).toHaveLength(before + 3);
});

it("never renews from polls, filter changes or strict resubscription", async () => {
  const s = stubServer(() => [200, page]);
  const view = (to: string) => <StrictMode><DecisionsView client={s.client} filterTo={to} transport="poll" pollInterval={1} /></StrictMode>;
  const ui = render(view("user-1"));
  await tick(1999);
  const n = s.calls.length;
  await tick(1);
  expect(s.calls).toHaveLength(n + 1);
  await tick(596000);
  ui.rerender(view("user-2"));
  await tick(2000);
  const stopped = s.calls.length;
  await tick(4000);
  expect(s.calls).toHaveLength(stopped);
  expect(activity(s.calls)).toEqual(["open"]);
  expect(screen.getByText(/Updates paused/)).toBeVisible();
});

it("starts once on intersection, stops offscreen and resumes without a second open", async () => {
  let intersect = (_visible: boolean) => {};
  vi.stubGlobal("IntersectionObserver", class {
    constructor(callback: (entries: { isIntersecting: boolean }[]) => void) {
      intersect = visible => callback([{ isIntersecting: visible }]);
    }
    observe() {}
    disconnect() {}
  });
  const s = stubServer(() => [200, page]);
  vi.stubGlobal("fetch", s.fetchImpl);
  defineDecisionsElement();
  const host = document.createElement(TAG_NAME);
  host.setAttribute("transport", "poll");
  try {
    await act(async () => { document.body.append(host); });
    await tick(12000);
    expect(s.calls).toHaveLength(0);
    await act(async () => intersect(true));
    await act(async () => intersect(false));
    await tick(12000);
    expect(s.calls).toHaveLength(1);
    await act(async () => intersect(true));
    expect(s.calls).toHaveLength(2);
    expect(activity(s.calls)).toEqual(["open"]);
  } finally { act(() => host.remove()); }
});

it("renews on a successful write without counting its follow-up read as activity", async () => {
  const s = stubServer(c => c.method === "POST" ? [200, {}] : [200, c.url.endsWith("/a") ? card : page]);
  render(<DecisionsView client={s.client} mode="card" decisionId="a" pollInterval={300} />);
  await tick(590000);
  fireEvent.click(screen.getByRole("button", { name: "Set aside" }));
  await tick();
  expect(s.calls.filter(c => c.method === "POST")).toHaveLength(1);
  expect(activity(s.calls)).toEqual(["open"]);
  await tick(20000);
  expect(screen.queryByText(/Updates paused/)).toBeNull();
  await tick(580000);
  expect(screen.getByText(/Updates paused/)).toBeVisible();
});
