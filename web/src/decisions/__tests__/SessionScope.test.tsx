import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { documentSessions, SessionStore } from "../sessionStore";
import { createDecisionsClient } from "../api";
import { DecisionsApp } from "../DecisionsApp";
import { envelope, makeCard } from "./testkit";

const original = location.href;
const card = makeCard();
const page = envelope([card]);
const tick = async (ms = 0) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
const mount = (base: string) => render(<DecisionsApp apiBase={base} transport="poll" mode="card" decisionId={card.id} />);
function address(parts: string, event = "hashchange") {
  history.replaceState({ i: 4 }, "", "/view?a=%20#raw=%2b&" + parts + "&x=1");
  fireEvent(window, new Event(event));
}
function server() {
  const posts: string[] = [], reads: string[] = [], fragments: string[] = [];
  let finish = (_result: Response) => {};
  const pending = new Promise<Response>(resolve => { finish = resolve; });
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    if (url.endsWith("/session")) {
      posts.push(url.split("/api/")[0] + ":" + JSON.parse(String(init.body)).token);
      fragments.push(location.hash);
      return posts.length === 1 ? pending : Response.json({ secret: "new" });
    }
    reads.push(url.split("/api/")[0] + ":" + new Headers(init.headers).get("X-Mtix-Session"));
    return Response.json(url.split("?")[0]?.endsWith("/decisions") ? page : card);
  });
  return { posts, reads, fragments, finish };
}
beforeEach(() => { vi.useFakeTimers(); });
afterEach(() => {
  history.replaceState(null, "", original);
  vi.restoreAllMocks();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it.each(["pending", "success", "empty"])("observes replacement tokens after %s and refuses Back", async path => {
  const s = server(), base = "/" + path;
  const a = "a".repeat(20) + path, b = "b".repeat(20) + path;
  if (path !== "empty") address("token=" + a);
  const first = mount(base);
  mount(base + "-other");
  await tick();
  if (path === "success") { s.finish(Response.json({ secret: "earlier" })); await tick(); }
  address("token=" + b);
  expect(location.hash).toBe("#raw=%2b&x=1");
  expect(location.search).toBe("?a=%20");
  expect(history.state).toEqual({ i: 4 });
  await tick();
  if (path !== "success") s.finish(Response.json({ secret: path === "empty" ? "new" : "late" }));
  await tick();
  expect(s.posts).toEqual((path === "empty" ? [b] : [a, b]).map(token => base + ":" + token));
  expect(s.fragments.every(h => h === "#raw=%2b&x=1")).toBe(true);
  expect(sessionStorage.getItem("mtix-decisions-secret:" + base)).toBe("new");
  address("token=" + b, "popstate");
  await tick();
  expect(location.hash).toBe("#raw=%2b&x=1");
  expect(within(first.container).getByRole("alert")).toHaveTextContent(/already used/i);
  first.unmount();
  address("token=" + "c".repeat(20) + path);
  await tick();
  expect(s.posts[s.posts.length - 1]).toContain(base + "-other:");
});

it.each(["equal", "different"])("scrubs %s token parts before either root can send", async path => {
  const s = server(), token = "duplicate_token_" + path;
  address("token=" + token + "&token=" + token + (path === "equal" ? "" : "x"));
  mount("/first-" + path);
  mount("/second-" + path);
  await tick();
  expect(location.hash).toBe("#raw=%2b&x=1");
  expect(s.posts).toEqual(path === "equal" ? ["/first-equal:" + token] : []);
  if (path === "different") expect(screen.getByRole("alert")).toHaveTextContent(/token|link/i);
  s.finish(Response.json({ secret: "ok" }));
  await tick();
});

it.each(["failure", "timeout"])("keeps same-base siblings and remounts anonymous after %s", async path => {
  const s = server(), base = "/old-" + path;
  for (const b of [base, base + "-other"]) sessionStorage.setItem("mtix-decisions-secret:" + b, "previous");
  address("token=previous_session_" + path);
  const first = mount(base), sibling = mount(base);
  mount(base + "-other");
  await tick();
  expect(s.reads).not.toContain(base + ":previous");
  expect(s.reads).toContain(base + "-other:previous");
  if (path === "failure") s.finish(Response.json({}, { status: 403 }));
  await tick(30001);
  first.unmount();
  const later = mount(base);
  await tick();
  for (const view of [sibling, later]) {
    const ui = within(view.container);
    expect(ui.getByRole("alert")).toHaveTextContent(/session/i);
    fireEvent.click(ui.getByRole("radio", { name: /from asker: approve End of option/ }));
    expect(ui.getByText("Send answer")).toHaveAttribute("aria-disabled", "true");
    expect(ui.queryByText("Set aside")).toBeNull();
  }
  expect(s.reads).toContain(base + ":null");
  expect(s.reads).not.toContain(base + ":previous");
  address("token=recover_session_" + path);
  await tick();
  expect(s.reads).toContain(base + ":new");
});

it.each(["success", "failure", "timeout", "navigation", "invalid", "conflict"])("releases address data on %s", async mode => {
  const store = new SessionStore();
  const client = createDecisionsClient();
  const first = mode === "invalid" ? "invalid_sample" : "first_sample_for_" + mode;
  let count = 0;
  client.exchangeSession = async () => {
    count++;
    if (mode === "failure") throw new Error(first);
    if (mode === "timeout" || mode === "navigation") await new Promise<void>(() => {});
  };
  const binding = store.binding("", client);
  history.replaceState(null, "", "/decisions#token=" + first + (mode === "conflict" ? "&token=second_sample_value" : ""));
  const leave = binding.subscribe(() => {});
  try {
    if (mode === "navigation") address("keep=1");
    await tick(30001);
    expect(JSON.stringify(store, (_, v) => v instanceof Map || v instanceof Set ? [...v] : v)).not.toContain(first);
    if (mode === "success") {
      expect(binding.snapshot().phase).toBe("open");
      address("token=second_sample_value");
      await tick();
      address("token=" + first, "popstate");
      expect(count).toBe(2);
      expect(binding.snapshot().error).toMatch(/already used/i);
    }
    expect(binding.snapshot().error).toMatch(/Request a new link/);
    expect(binding.snapshot().error).not.toContain(first);
  } finally { leave(); }
});

function freshStore() {
  return documentSessions(document.implementation.createHTMLDocument());
}

async function reload() {
  vi.resetModules();
  const api = await import("../api");
  const sessions = await import("../sessionStore");
  return { client: api.createDecisionsClient, store: sessions.documentSessions(document) };
}

it.each(["failure", "timeout", "invalid", "success", "plain", "discovery"])("reload preserves only a usable session: %s", async mode => {
  const key = "mtix-decisions-secret:";
  sessionStorage.setItem(key, "previous");
  sessionStorage.setItem(key + "/other", "unrelated");
  const seen: (string | null)[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    seen.push(new Headers(init.headers).get("X-Mtix-Session"));
    if (!url.endsWith("/session")) return Response.json(envelope([]));
    if (mode === "timeout") return new Promise<Response>(() => {});
    return mode === "success" ? Response.json({ secret: "replacement" }) : Response.json({}, { status: 403 });
  });
  const hash = mode === "plain" ? "" : "#token=" + (mode === "invalid" ? "short" : "reload_sample_link_" + mode);
  history.replaceState(null, "", "/decisions" + hash);
  const initial = await reload();
  expect(initial.client().hasSession()).toBe(true);
  const first = initial.store;
  if (mode === "discovery") first.enterRoute(false, () => {});
  const leave = first.binding("", initial.client()).subscribe(() => {});
  await tick(30001);
  leave();
  expect(location.hash).toBe("");
  const next = await reload();
  const client = next.client();
  const stop = next.store.binding("", client).subscribe(() => {});
  try {
    await client.list();
    const want = mode === "plain" ? "previous" : mode === "success" ? "replacement" : null;
    expect(sessionStorage.getItem(key)).toBe(want);
    expect(seen[seen.length - 1]).toBe(want);
    if (mode !== "plain") expect(seen).not.toContain("previous");
    await next.client({ apiBase: "/other" }).list();
    expect(seen[seen.length - 1]).toBe("unrelated");
  } finally {
    stop();
    sessionStorage.removeItem(key);
    sessionStorage.removeItem(key + "/other");
  }
});

it.each(["navigation", "timeout", "remove", "hidden"])("clears the live job before unlink and rejects late delivery: %s", async mode => {
  const store = freshStore();
  const base = "/dispose-" + mode;
  let release = (_response: Response) => {};
  let signal: AbortSignal | null | undefined;
  const client = createDecisionsClient({ apiBase: base, fetchImpl: (_url, init) => {
    signal = init?.signal;
    return new Promise<Response>(resolve => { release = resolve; });
  } });
  vi.spyOn(document, "hidden", "get").mockReturnValue(mode === "hidden");
  history.replaceState(null, "", "/decisions#token=sample_disposal_link");
  const binding = store.binding(base, client);
  const leave = binding.subscribe(() => {});
  const live = store as unknown as { attempt?: { token: string; controller: AbortController } };
  const job = live.attempt;
  if (!job) throw new Error("No pending exchange");
  let atUnlink: string | undefined;
  Object.defineProperty(store, "attempt", {
    configurable: true, get: () => atUnlink === undefined ? job : undefined,
    set(value) { if (value === undefined) atUnlink = job.token; },
  });
  try {
    if (mode !== "hidden") {
      expect(job.token).toBe("");
      expect(signal).toBe(job.controller.signal);
    }
    expect(job.controller.signal.aborted).toBe(false);
    if (mode === "timeout") await tick(30000);
    else if (mode === "navigation") address("keep=1");
    else { leave(); await Promise.resolve(); }
    expect(job.controller.signal.aborted).toBe(true);
    expect(atUnlink).toBe("");
    const before = binding.snapshot();
    release(Response.json({ secret: "late" }));
    await tick();
    expect(client.hasSession()).toBe(false);
    expect(sessionStorage.getItem("mtix-decisions-secret:" + base)).toBeNull();
    expect(binding.snapshot()).toBe(before);
  } finally { leave(); }
});

it.each(["getItem", "setItem"])("fails closed with unavailable storage: %s", async method => {
  const base = "/blocked-" + method;
  const key = "mtix-decisions-secret:" + base;
  const storage = window.sessionStorage;
  storage.setItem(key, "previous");
  expect(storage.getItem(key)).toBe("previous");
  // The test runner and window can expose different Storage constructors.
  const proto = Object.getPrototypeOf(storage) as Storage;
  const broken = () => { throw new Error("unavailable"); };
  if (method === "getItem") {
    vi.spyOn(proto, "getItem").mockImplementation(broken);
    expect(() => window.sessionStorage.getItem(key)).toThrow("unavailable");
  } else {
    vi.spyOn(proto, "setItem").mockImplementation(broken);
    expect(() => window.sessionStorage.setItem(key, "previous")).toThrow("unavailable");
  }
  const client = createDecisionsClient({ apiBase: base });
  expect(client.hasSession()).toBe(false);
  history.replaceState(null, "", "/decisions#token=short");
  const leave = freshStore().binding(base, client).subscribe(() => {});
  try { expect(client.hasSession()).toBe(false); } finally { leave(); }
});

it("keeps failed retirement across reload until a successful exchange", async () => {
  const key = "mtix-decisions-secret:";
  const storage = window.sessionStorage;
  storage.setItem(key, "previous");
  storage.setItem(key + "/other", "unrelated");
  history.replaceState({ tab: 7 }, "", "/decisions");
  const first = await reload();
  const client = first.client();
  expect(client.hasSession()).toBe(true);
  const proto = Object.getPrototypeOf(storage) as Storage;
  const broken = () => { throw new Error("storage offline"); };
  const remove = vi.spyOn(proto, "removeItem").mockImplementation(broken);
  const write = vi.spyOn(proto, "setItem").mockImplementation(broken);
  expect(() => window.sessionStorage.removeItem(key)).toThrow("storage offline");
  expect(() => window.sessionStorage.setItem(key, "")).toThrow("storage offline");
  history.replaceState(history.state, "", "/decisions#token=short");
  const leave = first.store.binding("", client).subscribe(() => {});
  leave();
  remove.mockRestore();
  write.mockRestore();
  expect(storage.getItem(key)).toBe("previous");
  expect(history.state.tab).toBe(7);
  expect(JSON.stringify(history.state)).not.toContain("short");
  const next = await reload();
  const reader = next.client();
  expect(reader.hasSession()).toBe(false);
  expect(next.client({ apiBase: "/other" }).hasSession()).toBe(true);
  const binding = next.store.binding("", reader);
  const stop = binding.subscribe(() => {});
  try {
    expect(binding.snapshot().error).toContain("Request a new link");
    vi.stubGlobal("fetch", async () => Response.json({ secret: "replacement" }));
    history.replaceState(history.state, "", "/decisions#token=sample_fresh_recovery");
    fireEvent(window, new Event("hashchange"));
    await tick();
    expect(history.state).toEqual({ tab: 7 });
    expect(storage.getItem(key)).toBe("replacement");
    expect((await reload()).client().hasSession()).toBe(true);
  } finally {
    stop();
    storage.removeItem(key);
    storage.removeItem(key + "/other");
  }
});

it.each(["new entry", "success then Back", "failed then Forward"])("reconciles marked reload: %s", async mode => {
  const base = "/history";
  const key = "mtix-decisions-secret:" + base;
  sessionStorage.setItem(key, "previous");
  const marked = { entry: "older", mtixDecisionRecovery: [base] };
  history.replaceState(marked, "", "/decisions?older");
  const seen: (string | null)[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    if (url.endsWith("/session")) return Response.json({ secret: "replacement" });
    seen.push(new Headers(init.headers).get("X-Mtix-Session"));
    return Response.json(envelope([]));
  });
  const runtime = await reload();
  const client = runtime.client({ apiBase: base });
  const binding = runtime.store.binding(base, client);
  const leave = binding.subscribe(() => {});
  try {
    expect(binding.snapshot().phase).toBe("failed");
    expect(client.hasSession()).toBe(false);
    history.pushState({ entry: "newer" }, "", "/decisions?newer");
    if (mode === "success then Back") {
      history.replaceState(history.state, "", "/decisions?newer#token=sample_history_recovery");
      fireEvent(window, new Event("hashchange"));
      await tick();
      expect(binding.snapshot().phase).toBe("open");
      history.back();
      await tick(10);
      expect(history.state).toEqual({ entry: "older" });
      expect(binding.snapshot().phase).toBe("open");
      await client.list();
      expect(seen).toEqual(["replacement"]);
    } else {
      if (mode === "failed then Forward") {
        history.back();
        await tick(10);
        expect(history.state).toEqual(marked);
        history.forward();
        await tick(10);
      }
      expect(history.state.entry).toBe("newer");
      await client.list();
      expect(seen).toEqual([null]);
      expect(sessionStorage.getItem(key)).toBeNull();
      expect(binding.snapshot().phase).toBe("failed");
      expect(binding.snapshot().error).toContain("Request a new link");
    }
  } finally { leave(); sessionStorage.removeItem(key); }
});

it("rechecks a marked entry on Back even for an already mounted client", async () => {
  const base = "/mounted";
  const key = "mtix-decisions-secret:" + base;
  sessionStorage.setItem(key, "previous");
  history.replaceState({ mtixDecisionRecovery: [base] }, "", "/decisions?older");
  history.pushState({ entry: "newer" }, "", "/decisions?newer");
  const runtime = await reload();
  const client = runtime.client({ apiBase: base });
  const binding = runtime.store.binding(base, client);
  const leave = binding.subscribe(() => {});
  try {
    expect(client.hasSession()).toBe(true);
    history.back();
    await tick(10);
    expect(location.search).toBe("?older");
    expect(binding.snapshot().phase).toBe("failed");
    history.forward();
    await tick(10);
    expect(location.search).toBe("?newer");
    expect(binding.snapshot().phase).toBe("failed");
    expect(client.hasSession()).toBe(false);
  } finally { leave(); sessionStorage.removeItem(key); }
});
