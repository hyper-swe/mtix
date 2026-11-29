import { describe, it, expect, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import { Dashboard } from "../Dashboard";
import { DashboardView } from "../DashboardView";
import type { Stats } from "../../types";
import * as api from "../../api";

vi.mock("../../api", () => ({
  getDashboardStats: vi.fn(),
}));

/**
 * MTIX-296 (FR-5.7): the status-breakdown tooltip share floors like every
 * other web percent. With 200 of 201 done the done segment reads 99%, never
 * 100%, and every other segment floors too.
 */

describe("Dashboard status breakdown tooltip floors", () => {
  const stats: Stats = {
    total_nodes: 201,
    by_status: { done: 200, open: 1 },
    by_priority: {},
    by_type: {},
    progress: 200 / 201,
    scope_id: "PROJ",
  };

  it("done segment reads 99% for 200 of 201, open reads 0%", () => {
    render(
      <Dashboard stats={stats} stories={[]} agentStats={[]} burndown={[]} onNavigate={vi.fn()} />,
    );
    expect(screen.getByTestId("bar-done")).toHaveAttribute("title", "done: 200 (99%)");
    expect(screen.getByTestId("bar-open")).toHaveAttribute("title", "open: 1 (0%)");
  });

  it("a status that is the whole total reads 100%", () => {
    render(
      <Dashboard
        stats={{ ...stats, total_nodes: 3, by_status: { done: 3 } }}
        stories={[]}
        agentStats={[]}
        burndown={[]}
        onNavigate={vi.fn()}
      />,
    );
    expect(screen.getByTestId("bar-done")).toHaveAttribute("title", "done: 3 (100%)");
  });

  it("2 of 3 floors to 66%, not 67%", () => {
    render(
      <Dashboard
        stats={{ ...stats, total_nodes: 3, by_status: { done: 2, open: 1 } }}
        stories={[]}
        agentStats={[]}
        burndown={[]}
        onNavigate={vi.fn()}
      />,
    );
    expect(screen.getByTestId("bar-done")).toHaveAttribute("title", "done: 2 (66%)");
    expect(screen.getByTestId("bar-open")).toHaveAttribute("title", "open: 1 (33%)");
  });
});

describe("DashboardView status breakdown tooltip floors", () => {
  it("done segment reads 99% for 200 of 201, open reads 0%", async () => {
    vi.mocked(api.getDashboardStats).mockResolvedValue({
      total: 201,
      counts: { done: 200, open: 1 },
    } as never);
    const { container } = render(<DashboardView onNavigate={vi.fn()} />);
    await waitFor(() => expect(screen.getByText("Status Breakdown")).toBeInTheDocument());
    expect(container.querySelector('[title^="done:"]')).toHaveAttribute("title", "done: 200 (99%)");
    expect(container.querySelector('[title^="open:"]')).toHaveAttribute("title", "open: 1 (0%)");
  });

  it("2 of 3 floors to 66%", async () => {
    vi.mocked(api.getDashboardStats).mockResolvedValue({
      total: 3,
      counts: { done: 2, open: 1 },
    } as never);
    const { container } = render(<DashboardView onNavigate={vi.fn()} />);
    await waitFor(() => expect(screen.getByText("Status Breakdown")).toBeInTheDocument());
    expect(container.querySelector('[title^="done:"]')).toHaveAttribute("title", "done: 2 (66%)");
  });
});
