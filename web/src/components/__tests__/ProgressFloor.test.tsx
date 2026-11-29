import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import { ProgressBar } from "../ProgressBar";
import { BreadcrumbProgress } from "../BreadcrumbProgress";
import { ProgressRing } from "../ProgressRing";
import { TreeView } from "../TreeView";
import { Dashboard } from "../Dashboard";
import { NodeListView } from "../NodeListView";
import { ThemeProvider } from "../../contexts/ThemeContext";
import type { TreeItem } from "../../hooks/useNodeStore";
import type { Node, Stats } from "../../types";
import * as api from "../../api";

vi.mock("../../api", () => ({
  listNodes: vi.fn(),
}));

/**
 * MTIX-296 (FR-5.7): every web percent floors, aria values included, and
 * only a complete value reads 100. 200/201 is the reported case.
 */

const PARTIAL = 200 / 201; // reads 99, never 100
const TWO_THIRDS = 2 / 3; // reads 66, never 67

function makeNode(overrides: Partial<Node> = {}): Node {
  return {
    id: "PROJ-1",
    parent_id: "",
    project: "PROJ",
    depth: 0,
    seq: 1,
    title: "Test Node",
    description: "",
    prompt: "",
    acceptance: "",
    labels: [],
    priority: 3,
    status: "open",
    node_type: "story",
    issue_type: "task",
    creator: "",
    assignee: "",
    agent_state: "idle",
    weight: 1,
    progress: 0,
    content_hash: "",
    child_count: 0,
    created_at: null,
    updated_at: null,
    closed_at: null,
    defer_until: null,
    deleted_at: null,
    ...overrides,
  };
}

describe("ProgressBar floors", () => {
  it("200/201 reads 99 in aria value, aria label, text and fill width", () => {
    render(<ProgressBar progress={PARTIAL} showLabel />);
    const bar = screen.getByRole("progressbar");
    expect(bar).toHaveAttribute("aria-valuenow", "99");
    expect(bar).toHaveAttribute("aria-label", "99% complete");
    expect(screen.getByText("99%")).toBeInTheDocument();
    expect(screen.getByTestId("progress-fill").style.width).toBe("99%");
  });

  it("2/3 reads 66 and 999/1000 reads 99", () => {
    const { rerender } = render(<ProgressBar progress={TWO_THIRDS} showLabel />);
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "66");
    rerender(<ProgressBar progress={999 / 1000} showLabel />);
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "99");
  });

  it("1/1 reads 100 and 0/1 reads 0", () => {
    const { rerender } = render(<ProgressBar progress={1} showLabel />);
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "100");
    rerender(<ProgressBar progress={0} showLabel />);
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "0");
  });

  it("NaN reads 0 and a value above one reads 100", () => {
    const { rerender } = render(<ProgressBar progress={Number.NaN} showLabel />);
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "0");
    rerender(<ProgressBar progress={2.5} showLabel />);
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "100");
  });
});

describe("BreadcrumbProgress floors", () => {
  it("200/201 reads 99% overall", () => {
    render(<BreadcrumbProgress progress={PARTIAL} openCount={1} activeAgents={0} />);
    expect(screen.getByText("99% overall")).toBeInTheDocument();
  });
});

describe("ProgressRing floors", () => {
  it("200/201 reads 99 in aria value and label", () => {
    render(<ProgressRing progress={PARTIAL} />);
    const ring = screen.getByRole("progressbar");
    expect(ring).toHaveAttribute("aria-valuenow", "99");
    expect(ring).toHaveAttribute("aria-label", "99% complete");
  });
});

describe("TreeView floors", () => {
  it("a parent at 200/201 shows 99%", () => {
    const items: TreeItem[] = [
      {
        node: makeNode({ id: "S-1", title: "Parent", child_count: 201, progress: PARTIAL }),
        depth: 0,
        isExpanded: false,
        hasChildren: true,
        isLoadingChildren: false,
      },
    ];
    render(
      <ThemeProvider>
        <TreeView items={items} selectedId={null} onSelect={vi.fn()} onToggleExpand={vi.fn()} />
      </ThemeProvider>,
    );
    expect(screen.getByText("99%")).toBeInTheDocument();
    expect(screen.queryByText("100%")).toBeNull();
  });
});

describe("Dashboard floors", () => {
  const stats: Stats = {
    total_nodes: 201,
    by_status: { done: 200, open: 1 },
    by_priority: {},
    by_type: {},
    progress: PARTIAL,
    scope_id: "PROJ",
  };

  it("overall bar and per-story percent read 99", () => {
    render(
      <Dashboard
        stats={stats}
        stories={[
          { id: "PROJ-1", title: "Almost", progress: PARTIAL, status: "in_progress", childCount: 201 },
        ]}
        agentStats={[]}
        burndown={[]}
        onNavigate={vi.fn()}
      />,
    );
    const story = screen.getByTestId("story-PROJ-1");
    expect(story).toHaveTextContent("99%");
    expect(story).not.toHaveTextContent("100%");
    const overall = screen.getByTestId("overall-progress");
    expect(overall).toHaveTextContent("99%");
  });
});

describe("NodeListView floors", () => {
  beforeEach(() => {
    vi.mocked(api.listNodes).mockResolvedValue({
      nodes: [makeNode({ id: "PROJ-1", title: "Almost", progress: PARTIAL })],
      total: 1,
    } as never);
  });

  it("row text and bar width read 99", async () => {
    const { container } = render(<NodeListView onSelectNode={vi.fn()} />);
    await waitFor(() => expect(screen.getByText("Almost")).toBeInTheDocument());
    expect(screen.getByText("99%")).toBeInTheDocument();
    expect(screen.queryByText("100%")).toBeNull();
    expect(container.querySelector('[style*="width: 99%"]')).not.toBeNull();
  });
});
