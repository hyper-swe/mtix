import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { NavigationProvider } from "../../contexts/NavigationContext";
import { DecisionsPage } from "../DecisionsPage";
import { envelope, makeCard } from "./testkit";

// Simulate a new document with a fresh entry allocator but surviving browser state.
vi.hoisted(() => { vi.resetModules(); });

afterEach(() => {
  history.replaceState(null, "", "/");
  vi.unstubAllGlobals();
});

it("restores distinct filters, rows and positions across a reloaded History entry and a new one", async () => {
  const closed = (id: string) => makeCard({ id, short_id: "d-" + id, state: "withdrawn", requires_outcome: false });
  const a = closed("alpha");
  const b = closed("beta");
  history.replaceState({ decisionEntry: 1 }, "", "/decisions/history");
  vi.stubGlobal("WebSocket", undefined);
  vi.stubGlobal("fetch", async (url: string) => {
    const q = new URL(url, location.origin).searchParams;
    if (q.get("view") !== "history") return Response.json(envelope([a, b]));
    const rows = q.has("q") ? [q.get("q") === "alpha" ? a : b] : [];
    return Response.json({ ...envelope(rows), view: "history", awaiting_outcome: 0, unknown_time_left_out: 0 });
  });
  render(<NavigationProvider><DecisionsPage /></NavigationProvider>);
  const root = await screen.findByTestId("decisions-page");
  const apply = async (value: string, scroll: number) => {
    await screen.findByText("No closed decisions match.");
    fireEvent.change(screen.getByLabelText("Search history"), { target: { value } });
    fireEvent.click(screen.getByText("Apply filters"));
    await screen.findByText("Open d-" + value);
    root.scrollTop = scroll;
    return history.state.decisionEntry;
  };
  const first = await apply("alpha", 72);
  fireEvent.click(screen.getByText("Back to list"));
  fireEvent.click(await screen.findByText("History (2)"));
  const second = await apply("beta", 146);
  for (const go of ["back", "forward", "back", "forward"] as const) {
    history[go]();
    await screen.findByText("History (2)");
    history[go]();
    const back = go === "back";
    await screen.findByLabelText("Search history");
    expect(screen.getByLabelText("Search history")).toHaveValue(back ? "alpha" : "beta");
    expect(await screen.findByText(back ? "Open d-alpha" : "Open d-beta")).toBeVisible();
    expect(screen.getAllByRole("article")).toHaveLength(1);
    expect(root.scrollTop).toBe(back ? 72 : 146);
    expect(history.state.decisionEntry).toBe(back ? first : second);
    expect(location.href + JSON.stringify(history.state)).not.toMatch(/alpha|beta/);
  }
  expect(first).not.toEqual(second);
  expect(typeof second).toBe("string");
});
