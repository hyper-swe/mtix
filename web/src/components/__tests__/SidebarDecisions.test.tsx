import { act, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { NavigationProvider } from "../../contexts/NavigationContext";
import { Sidebar } from "../Sidebar";

afterEach(() => { vi.unstubAllGlobals(); });

it.each([404, 503, 200, 204])("gates Decisions on the route response (%i)", async status => {
  const data = status === 503 ? { error: { code: "DECISIONS_UNAVAILABLE" } } : { items: [] };
  const probe = vi.fn(async () => new Response(status === 204 ? null : JSON.stringify(data), { status }));
  vi.stubGlobal("fetch", probe);
  const nodeStore = { flatTree: () => [] } as unknown as Parameters<typeof Sidebar>[0]["nodeStore"];
  await act(async () => {
    render(<NavigationProvider><Sidebar nodeStore={nodeStore} /></NavigationProvider>);
    expect(screen.queryByText("Decisions Board")).toBeNull();
  });
  expect(probe.mock.calls.flat()).toContain("/api/v1/decisions");
  expect(Boolean(screen.queryByText("Decisions Board"))).toBe(status === 200);
  expect(screen.getByText("Kanban Board")).toBeInTheDocument();
});
