import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { ThemeProvider, useTheme } from "../../contexts/ThemeContext";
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
  sessionStorage.removeItem("mtix-decision-return");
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
  if (!count) {
    const message = screen.getByText(/Request a new link/);
    expect(message).toBeVisible();
    expect(message).not.toHaveTextContent("..");
  }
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
  const root = screen.getByTestId("decisions-page");
  expect(root.querySelector("mtix-decisions-v1")).toBeNull();
  expect(root.querySelector("h1")?.textContent).toBe("Decisions Board");
  expect(document.title).toContain("Decisions Board");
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

it.each(["404", "hang"])("shows the card without a session after %s", async mode => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", undefined);
  history.replaceState(null, "", "/decisions#token=sample_guest_page_" + mode);
  let release = () => {};
  const pending = new Promise<void>(resolve => { release = resolve; });
  vi.stubGlobal("fetch", async (url: string) => {
    if (!url.endsWith("/session")) return Response.json(envelope([makeCard()]));
    await pending;
    return Response.json({}, { status: 404 });
  });
  mount();
  await tick();
  const root = screen.getByTestId("decisions-page");
  expect(root?.querySelector('[role="status"]')).toHaveTextContent(/Opening session/);
  if (mode === "404") release();
  await tick(mode === "hang" ? 10001 : 0);
  expect(root?.textContent).toContain("Session could not be opened");
  expect(root?.textContent).toContain(makeCard().question);
  release();
  await tick();
});

it("announces a dropped link once and keeps its guest warning on a later visit", async () => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", undefined);
  history.replaceState(null, "", "/decisions#token=sample_unavailable_route");
  vi.stubGlobal("fetch", async () => new Response(null, { status: 404 }));
  const first = mount();
  await tick();
  expect(screen.getByRole("alert")).toHaveTextContent(/Session link interrupted/);
  first.unmount();
  history.replaceState(null, "", "/decisions");
  vi.stubGlobal("fetch", async () => Response.json(envelope([])));
  mount();
  await tick();
  expect(screen.getByText(/Session link interrupted/)).toBeVisible();
  expect(screen.queryByRole("alert")).toBeNull();
});

it.each(["history", "short", "bad/path"])("removes sign-in material before discovery under %s", async path => {
  vi.useFakeTimers();
  history.replaceState(null, "", "/decisions/" + path + "?open=random#token=sample_nested_link");
  const seen: string[] = [];
  vi.stubGlobal("fetch", async () => {
    seen.push(location.href);
    return Response.json({}, { status: 404 });
  });
  mount();
  await tick();
  expect(seen.length).toBeGreaterThan(0);
  expect([...seen, location.href, document.title].join(" ")).not.toMatch(/sample_nested_link|random/);
});

it.each(["d-f96", "0192f3a0"])("opens %s, copies its canonical id and follows history without choosing an answer", async ref => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", undefined);
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const card = makeCard({ short_id: "d-f96da905" });
  const full = "/decisions/" + card.id;
  history.replaceState(null, "", "/decisions/" + ref + "?option=approve&note=injected");
  const before = history.length;
  vi.stubGlobal("fetch", async (url: string) =>
    Response.json((url.endsWith("/" + ref) || url.endsWith("/" + card.id)) ? card : envelope([card])));
  mount();
  await tick();
  expect(location.pathname + location.search).toBe(full);
  expect(history.length).toBe(before);
  expect(screen.getByRole("textbox")).toHaveValue("");
  expect(screen.getByRole("radio", { name: /from asker: approve End of option/ })).not.toBeChecked();
  fireEvent.click(screen.getByRole("button", { name: "Copy link" }));
  await tick();
  expect(writeText).toHaveBeenCalledWith(location.origin + full);
  fireEvent.click(screen.getByText("Back to list"));
  await tick();
  expect(location.pathname).toBe("/decisions");
  fireEvent.click(screen.getByText("Open " + card.short_id));
  await tick();
  expect(location.pathname).toBe(full);
  expect(history.length).toBe(before + 2);
  history.back();
  await tick(50);
  expect(location.pathname).toBe("/decisions");
  expect(screen.queryByText("Copy link")).toBeNull();
  history.forward();
  await tick(50);
  expect(location.pathname).toBe(full);
  expect(screen.getByText("Copy link")).toBeVisible();
});

it.each(["bad/path", "bad%2Fpath", "plain404", "missing", "d-7"])("offers a safe return from %s", async id => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", undefined);
  history.replaceState(null, "", "/decisions/" + id);
  const details: string[] = [];
  const candidates = "Matches d-7abc1234 and d-7def5678";
  vi.stubGlobal("fetch", async (url: string) => {
    if (!url.includes("/decisions/")) return Response.json(envelope([]));
    details.push(url);
    if (id.startsWith("bad") || id === "plain404") return new Response("Not found", { status: 404 });
    if (id === "d-7") return Response.json({ error: { code: "AMBIGUOUS_ID", message: candidates } }, { status: 409 });
    return Response.json({ error: { code: "NOT_FOUND", message: "Unknown" } }, { status: 404 });
  });
  mount();
  await tick();
  expect(screen.getByText(id === "d-7" ? /more than one/i : /not on this board/i)).toBeVisible();
  if (id === "d-7") expect(screen.getByRole("alert")).toHaveTextContent(candidates);
  if (id.startsWith("bad")) expect(details).toEqual([]);
  else expect(details).toContain("/api/v1/decisions/" + id);
  expect(screen.queryByText("Send answer")).toBeNull();
  fireEvent.click(screen.getByText("Back to list"));
  await tick();
  expect(location.pathname).toBe("/decisions");
});

function SwitchTheme() {
  const { toggleTheme } = useTheme();
  return <button onClick={toggleTheme}>Switch theme</button>;
}

it("uses ticket typography across theme changes and never embeds card pictures", async () => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", undefined);
  history.replaceState(null, "", "/decisions");
  const picture = "![Preview](https://example.org/preview.png)";
  const card = makeCard({ context: picture, answers: [{ id: "reply", answer_form: "free_text", option: null, channel: "web",
    decider: makeCard().asker, note: picture, input_value: null }],
    timeline: [{ event_id: "reply", kind: "answer", author: "author" }] });
  vi.stubGlobal("fetch", async (url: string) => Response.json(url.endsWith(card.id) ? card : envelope([card])));
  const old = localStorage.getItem("mtix-theme");
  const dark = document.documentElement.classList.contains("dark");
  localStorage.setItem("mtix-theme", "light");
  try {
    render(<ThemeProvider><SwitchTheme /><NavigationProvider><View /></NavigationProvider></ThemeProvider>);
    await tick();
    const board = screen.getByTestId("decisions-page");
    expect(document.documentElement).not.toHaveClass("dark");
    fireEvent.click(screen.getByText("Switch theme"));
    expect(board.closest(".dark")).toBe(document.documentElement);
    fireEvent.click(screen.getByText("Open " + card.short_id));
    await tick();
    const title = screen.getByRole("heading", { level: 2 });
    expect(title).toHaveClass("text-lg", "font-medium");
    expect(board.querySelector("img")).toBeNull();
    expect(board.querySelectorAll('a[href="https://example.org/preview.png"]')).toHaveLength(2);
    fireEvent.click(screen.getByText("Switch theme"));
    expect(board.closest(".dark")).toBeNull();
    expect(title).toBeVisible();
  } finally {
    document.documentElement.classList.toggle("dark", dark);
    if (old === null) localStorage.removeItem("mtix-theme");
    else localStorage.setItem("mtix-theme", old);
  }
});

it.each(["answered", "withdrawn", "superseded", "applied"] as const)("loads a fresh %s address outside the list", async state => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", undefined);
  const card = makeCard({ state });
  history.replaceState(null, "", "/decisions/" + card.id);
  vi.stubGlobal("fetch", async (url: string) => Response.json(url.endsWith(card.id) ? card : envelope([])));
  mount();
  await tick();
  expect(screen.getByRole("heading", { level: 2 })).toHaveTextContent(card.question ?? "");
  expect(screen.getByText("Copy link")).toBeVisible();
  expect(location.pathname).toBe("/decisions/" + card.id);
});

it("treats an empty decision id as the list without a detail request", async () => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", undefined);
  history.replaceState(null, "", "/decisions/");
  const before = history.length;
  const requests: string[] = [];
  vi.stubGlobal("fetch", async (url: string) => {
    requests.push(url);
    return Response.json(envelope([makeCard()]));
  });
  mount();
  await tick();
  expect(screen.getByText("Open " + makeCard().short_id)).toBeVisible();
  expect(requests.some(url => url.includes("/decisions/"))).toBe(false);
  expect(location.pathname).toBe("/decisions");
  expect(history.length).toBe(before);
});

it.each([true, false])("returns to the guest card only after successful sign-in: %s", async success => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", undefined);
  const card = makeCard();
  const path = "/decisions/" + card.id;
  let signedIn = false;
  history.replaceState(null, "", path + "?note=ignored#other");
  vi.stubGlobal("fetch", async (url: string) => {
    if (url.endsWith("/session")) {
      signedIn = success;
      return success ? Response.json({ secret: "sample" }) : Response.json({}, { status: 403 });
    }
    return Response.json(url.endsWith(card.id) ? card : envelope([card], signedIn ? {} : { viewer: undefined }));
  });
  const first = mount();
  await tick();
  expect(screen.getByText("Copy link")).toBeVisible();
  expect(sessionStorage.getItem("mtix-decision-return")).toBe(path);
  first.unmount();
  history.replaceState(null, "", "/decisions?open=nonce#token=sample_return_link_" + String(success));
  mount();
  await tick();
  expect(location.pathname + location.search + location.hash).toBe(success ? path : "/decisions");
  expect(sessionStorage.getItem("mtix-decision-return")).toBeNull();
  if (success) {
    expect(screen.getByText("Copy link")).toBeVisible();
    expect(screen.getByRole("textbox")).toHaveValue("");
  }
});

it.each(["//outside.invalid/x", "https://outside.invalid", "/decisions/../x", "/decisions/x?note=bad",
  "/decisions/x#token=bad", "/decisions/%2foutside", "/decisions/history"])(
  "ignores a non-card return path: %s", async path => {
    vi.useFakeTimers();
    vi.stubGlobal("WebSocket", undefined);
    sessionStorage.setItem("mtix-decision-return", path);
    history.replaceState(null, "", "/decisions#token=sample_return_invalid_" + path.length + "_" + path.charCodeAt(1));
    vi.stubGlobal("fetch", async (url: string) =>
      Response.json(url.endsWith("/session") ? { secret: "sample" } : envelope([])));
    mount();
    await tick();
    expect(location.pathname + location.search + location.hash).toBe("/decisions");
    expect(sessionStorage.getItem("mtix-decision-return")).toBeNull();
  });
