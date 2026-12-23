import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { NavigationProvider, useNavigation } from "../../contexts/NavigationContext";
import { Sidebar } from "../../components/Sidebar";
import { DecisionsPage } from "../DecisionsPage";
import { envelope, makeCard, stubServer } from "./testkit";

const nodes = { flatTree: () => [] } as unknown as Parameters<typeof Sidebar>[0]["nodeStore"];
function Content() {
  const { view, selectedNodeId } = useNavigation();
  return view === "decisions" ? <DecisionsPage /> : <p>{selectedNodeId ?? view}</p>;
}
async function mount(path: string, status = 200) {
  history.replaceState(null, "", path);
  const first = makeCard({ id: "a", short_id: "d-a" });
  const s = stubServer(({ url }) => {
    if (url.endsWith("/session")) return [200, { secret: "sample-session" }];
    if (url.includes("view=history")) return [status, { ...envelope([]), view: "history", awaiting_outcome: 1, unknown_time_left_out: 0 }];
    if (url.includes("cursor=next")) return [status, envelope([first, makeCard({ id: "b", state: "conflicted" })])];
    return [status, envelope([first, makeCard({ id: "c", to: "user-2" }),
      makeCard({ id: "d", view_flags: ["set_aside"] }), makeCard({ id: "e", state: "answered" })],
    { next_cursor: "next" })];
  });
  vi.stubGlobal("fetch", s.fetchImpl);
  vi.stubGlobal("WebSocket", undefined);
  await act(async () => { render(<NavigationProvider><Sidebar nodeStore={nodes} /><Content /></NavigationProvider>); });
  return s.calls;
}
afterEach(() => {
  vi.unstubAllGlobals();
  history.replaceState(null, "", "/");
  sessionStorage.removeItem("mtix-decisions-secret:");
});

it("gates direct navigation and exchanges the fragment once only on a supported server", async () => {
  for (const status of [404, 503, 200]) {
    const calls = await mount("/decisions?q=one#token=sample_link_for_view&keep=1", status);
    if (status !== 200) {
      expect(screen.getByText("all-issues")).toBeVisible();
      expect(screen.queryByText("Decisions Board")).toBeNull();
      expect(calls.some(c => c.method === "POST")).toBe(false);
      cleanup();
      continue;
    }
    expect(screen.getByTestId("decisions-page")).toBeVisible();
    await waitFor(() => expect(calls.filter(c => c.url.endsWith("/session"))).toHaveLength(1));
    expect(location.hash).toBe("#keep=1");
    await waitFor(() => expect(calls.some(c => c.headers["X-Mtix-Session"] === "sample-session")).toBe(true));
    expect(calls.filter(c => c.url.includes("activity="))).toHaveLength(1);
  }
});

it("pushes one decisions entry and restores tickets, decisions and filters on popstate", async () => {
  await mount("/?node=MTIX-7&q=one");
  const before = history.length;
  const choose = () => fireEvent.click(screen.getByRole("button", { name: /^Decisions Board/ }));
  choose();
  choose();
  expect(location.pathname + location.search).toBe("/decisions?q=one");
  expect(history.length).toBe(before + 1);
  const pop = (path: string) => {
    history.replaceState(null, "", path + "?q=one");
    fireEvent(window, new PopStateEvent("popstate"));
  };
  pop("/ticket/MTIX-7");
  expect(screen.getByText("MTIX-7")).toBeVisible();
  pop("/decisions");
  expect(screen.getByTestId("decisions-page")).toBeVisible();
  fireEvent.click(screen.getByText("All Issues"));
  expect(location.pathname + location.search).toBe("/?q=one");
});

it("counts waiting cards across pages without duplicate IDs or badge activity", async () => {
  const calls = await mount("/");
  expect(await screen.findByLabelText("2 waiting for your answer")).toHaveTextContent("2");
  expect(calls.every(c => !c.url.includes("activity="))).toBe(true);
});

it("counts waiting decisions independently when history opens directly", async () => {
  const calls = await mount("/decisions/history");
  expect(await screen.findByText("No closed decisions match.")).toBeVisible();
  expect(await screen.findByLabelText("2 waiting for your answer")).toHaveTextContent("2");
  expect(calls.every(c => !c.url.includes("activity="))).toBe(true);
});
