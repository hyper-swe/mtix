import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { NavigationProvider, useNavigation } from "../../contexts/NavigationContext";
import { defineDecisionsElement } from "../../embed/decisionsElement";
import { DecisionsPage } from "../DecisionsPage";
import { envelope, makeCard } from "./testkit";

function View() {
  const nav = useNavigation();
  return <>
    <button onClick={() => nav.navigateTo("all-issues")}>Leave</button>
    <output>{nav.decisionCount ?? 0}</output>
    {nav.view === "decisions" && <DecisionsPage />}
  </>;
}
const mount = () => render(<NavigationProvider><View /></NavigationProvider>);
const tick = async (ms = 0) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  history.replaceState(null, "", "/");
  sessionStorage.removeItem("mtix-decisions-secret:");
});

it.each(["404", "503", "network", "stall", "hidden", "away", "success"])("scrubs before probe and never replays on history: %s", async mode => {
  vi.useFakeTimers();
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(mode === "hidden");
  const token = "sample_route_link_" + mode;
  const clean = "/decisions?q=a%20b#left=%2b&right=3";
  history.replaceState({ id: 7 }, "", clean.replace("&right", "&token=" + token + "&right"));
  const seen: string[] = [];
  let posts = 0;
  let release = () => {};
  const pending = new Promise<void>(resolve => { release = resolve; });
  vi.stubGlobal("WebSocket", undefined);
  vi.stubGlobal("fetch", async (url: string) => {
    seen.push(location.hash);
    if (url.endsWith("/session")) { posts++; return Response.json({ secret: "sample" }); }
    if (mode === "network") throw new Error("offline");
    if (mode === "stall" || mode === "away") await pending;
    return Response.json(envelope([]), { status: Number(mode) || 200 });
  });
  mount();
  expect(location.pathname + location.search + location.hash).toBe(clean);
  expect(history.state).toEqual({ id: 7 });
  expect(seen.every(h => h === "#left=%2b&right=3")).toBe(true);
  if (mode === "hidden") expect(seen).toHaveLength(0);
  if (mode === "away") fireEvent.click(screen.getByText("Leave"));
  await tick(mode === "stall" || mode === "hidden" ? 31000 : 0);
  release();
  hidden.mockReturnValue(false);
  fireEvent(document, new Event("visibilitychange"));
  await tick();
  const count = mode === "success" ? 1 : 0;
  expect(posts).toBe(count);
  if (!count) expect(screen.getByText(/Request a new link/)).toBeVisible();
  expect(document.body.textContent).not.toContain(token);
  for (const path of ["/", clean]) {
    history.replaceState(null, "", path);
    fireEvent(window, new PopStateEvent("popstate"));
    await tick();
    expect(location.hash).not.toContain("token=");
  }
  expect(posts).toBe(count);
});

it.each(["failed", "loop", "refused", "by-id", "effective"])("publishes only complete waiting counts and recovers: %s", async mode => {
  let recovered = false;
  const first = makeCard({ id: "a" });
  const answer = { id: "response", option: null, input_value: null, note: "", channel: "web",
    decider: { id: first.to, kind: "user" } };
  const second = makeCard({ id: "b", answers: [{ ...answer, status: mode === "refused" ? "refused" : "agreeing" }],
    refused_answers: mode === "by-id" ? [answer.id] : [] });
  vi.stubGlobal("fetch", async (url: string) => {
    if (!url.includes("cursor=next")) return Response.json(envelope([first], { next_cursor: "next" }));
    if (!recovered && mode === "failed") return Response.json({}, { status: 503 });
    return Response.json(envelope([recovered ? makeCard({ id: "b" }) : second],
      { next_cursor: !recovered && mode === "loop" ? "next" : "" }));
  });
  await act(async () => { mount(); });
  const count = () => document.querySelector("output")?.textContent;
  expect(count()).toBe(["failed", "loop"].includes(mode) ? "0" : mode === "effective" ? "1" : "2");
  recovered = true;
  await act(async () => { fireEvent(document, new Event("visibilitychange")); });
  expect(count()).toBe("2");
});

it.each(["first", "last", "other", "leave"])("only the page owns the exchange: %s", async mode => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", undefined);
  defineDecisionsElement();
  const embed = document.createElement("mtix-decisions-v1");
  if (mode === "other") embed.setAttribute("api-base", "/other");
  const insert = async () => { await act(async () => { document.body.append(embed); }); };
  const posts: string[] = [];
  let release = () => {};
  const pending = new Promise<void>(resolve => { release = resolve; });
  vi.stubGlobal("fetch", async (url: string) => {
    if (!url.endsWith("/session")) return Response.json(envelope([makeCard()]));
    posts.push(url);
    await pending;
    return Response.json({ secret: "accepted" });
  });
  try {
    if (mode !== "last") await insert();
    history.replaceState(null, "", "/decisions#token=sample_route_owner_" + mode);
    mount();
    await tick();
    if (mode === "last") await insert();
    expect(posts).toEqual(["/api/v1/decisions/session"]);
    if (mode === "leave") fireEvent.click(screen.getByText("Leave"));
    else act(() => { embed.remove(); });
    await tick();
    release();
    await tick();
    expect(sessionStorage.getItem("mtix-decisions-secret:")).toBe(mode === "leave" ? null : "accepted");
    expect(posts).toHaveLength(1);
  } finally { release(); act(() => { embed.remove(); }); }
});

it("suspends the old viewer during a hidden replacement and after failure", async () => {
  vi.useFakeTimers();
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
  vi.stubGlobal("WebSocket", undefined);
  let posts = 0;
  vi.stubGlobal("fetch", async (url: string) => {
    if (url.endsWith("/session")) return ++posts === 1 ? Response.json({ secret: "first" }) : Response.json({}, { status: 403 });
    return Response.json(envelope([makeCard({ view_flags: ["needs_attention"] })]));
  });
  history.replaceState(null, "", "/decisions#token=sample_attention_link");
  mount();
  await tick();
  const root = screen.getByTestId("decisions-page").querySelector("mtix-decisions-v1")?.shadowRoot;
  if (!root) throw new Error("Missing decisions page root");
  expect(document.querySelector("output")?.textContent).toBe("1");
  const button = root.querySelector('[data-section="Needs attention"]');
  if (!button) throw new Error("Missing needs attention section");
  fireEvent.click(button);
  expect(root.textContent).toContain("Waiting for your answer");
  hidden.mockReturnValue(true);
  history.replaceState(null, "", "/decisions#token=sample_replacement_link");
  fireEvent(window, new Event("hashchange"));
  await tick();
  expect(posts).toBe(1);
  expect(root.textContent).toContain("Opening session");
  expect(root.textContent).not.toContain("Waiting for your answer");
  expect(document.querySelector("output")?.textContent).toBe("0");
  hidden.mockReturnValue(false);
  fireEvent(document, new Event("visibilitychange"));
  await tick();
  expect(posts).toBe(2);
  expect(root.textContent).toContain("Request a new link");
  expect(document.querySelector("output")?.textContent).toBe("0");
});

it("reserves the page open for the settled reader when exchange is delayed", async () => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", undefined);
  history.replaceState(null, "", "/decisions#token=sample_route_pending_open");
  let release = () => {};
  const pending = new Promise<void>(resolve => { release = resolve; });
  const opens: string[] = [];
  const posts: string[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    if (url.endsWith("/session")) {
      posts.push(url);
      await pending;
      return Response.json({ secret: "sample" });
    }
    if (url.includes("activity=open")) opens.push(new Headers(init.headers).get("X-Mtix-Session") ?? "guest");
    return Response.json(envelope([makeCard()]));
  });
  mount();
  await tick();
  expect(posts).toHaveLength(1);
  expect(opens).toEqual([]);
  release();
  await tick();
  expect(opens).toEqual(["sample"]);
});
