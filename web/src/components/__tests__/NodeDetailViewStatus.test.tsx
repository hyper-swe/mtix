import { afterEach, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { NodeDetailView } from "../NodeDetailView";
import { useNodeStore } from "../../hooks/useNodeStore";
import { del, get, patch, post, put } from "../../api/client";
import type { Node, Status } from "../../types";

afterEach(() => vi.unstubAllGlobals());

const path = "/api/v1/nodes/PROJ-1";

function View() {
  const store = useNodeStore();
  return <NodeDetailView nodeId="PROJ-1" nodeStore={store} onNavigate={vi.fn()} />;
}

// A stale open badge can race a claim or completion. Blocked is not stale.
function transport(initial: Status, current: Status = initial) {
  const replies: Response[] = [];
  const node: Node = {
    id: "PROJ-1", parent_id: "", project: "PROJ", depth: 0, seq: 1,
    title: "Status menu", description: "", prompt: "", acceptance: "",
    labels: [], priority: 3, status: initial, node_type: "epic", issue_type: "task",
    creator: "writer", assignee: "", agent_state: "idle", weight: 1, progress: 0,
    content_hash: "", child_count: 0, created_at: null, updated_at: null,
    closed_at: null, defer_until: null, deleted_at: null, annotations: [],
  };
  const writes: { url: string; actor: string | null; body: unknown }[] = [];
  const states: Record<string, Status> = {
    claim: "in_progress", done: "done", defer: "deferred", cancel: "cancelled", reopen: "open",
  };
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    const headers = new Headers(init.headers);
    const actor = headers.get("X-Agent-ID");
    if (init.method === "GET") {
      if (url === path) return Response.json(node);
      if (url === path + "/children") return Response.json({ children: [] });
      if (url.startsWith(path + "/activity")) return Response.json({ entries: [], total: 0 });
      return Response.json({ blockers: [], total: 0 });
    }
    const body = JSON.parse(String(init.body));
    writes.push({ url, actor, body });
    const action = url.slice(path.length + 1);
    const next = states[action];
    if (init.method !== "POST" || !next) return new Response(null, { status: 405 });
    if (action === "claim" && !actor) {
      return Response.json({ error: { code: "INVALID_INPUT", message: "X-Agent-ID header required for claim" } }, { status: 400 });
    }
    if (action === "cancel" && !body?.reason) return new Response(null, { status: 400 });
    if (action === "claim" && current !== "open") {
      const error = current === "blocked"
        ? { code: "NODE_BLOCKED", message: "node PROJ-1: node blocked" }
        : current === "in_progress"
          ? { code: "ALREADY_CLAIMED", message: "node PROJ-1: already claimed" }
          : { code: "INVALID_TRANSITION", message: "cannot claim node PROJ-1 in done status: invalid transition <now>" };
      const response = Response.json({ error }, { status: 409 });
      replies.push(response.clone());
      return response;
    }
    node.status = next;
    if (action === "claim") node.assignee = actor ?? "";
    return Response.json({ id: node.id, status: action === "claim" ? "claimed" : node.status });
  });
  return { writes, replies };
}

async function choose(target: Status) {
  fireEvent.click(await screen.findByTestId("status-badge"));
  fireEvent.click(screen.getByTestId("transition-" + target));
  if (target === "cancelled") fireEvent.click(screen.getByTestId("confirm-destructive"));
}

const cases: [Status, Status, string, string][] = [
  ["open", "in_progress", "claim", "IN PROGRESS"],
  ["in_progress", "done", "done", "DONE"],
  ["open", "deferred", "defer", "DEFERRED"],
  ["open", "cancelled", "cancel", "CANCELLED"],
  ["done", "open", "reopen", "OPEN"],
];

it.each(cases)("changes %s to %s via %s", async (from, to, action, badge) => {
  const { writes } = transport(from);
  render(<View />);
  await choose(to);
  await waitFor(() => expect(screen.getByTestId("status-badge")).toHaveTextContent(badge));
  expect(writes).toEqual([{
    url: path + "/" + action, actor: "web-user",
    body: action === "cancel" ? { reason: "Cancelled via UI" } : {},
  }]);
});

it("does not offer a manual block from in progress", async () => {
  const { writes } = transport("in_progress");
  render(<View />);
  fireEvent.click(await screen.findByTestId("status-badge"));
  expect(screen.getByTestId("transition-done")).toBeInTheDocument();
  expect(screen.queryByTestId("transition-blocked")).not.toBeInTheDocument();
  expect(writes).toHaveLength(0);
});

const refused: [Status, Status, string, string][] = [
  ["open", "in_progress", "ALREADY_CLAIMED", "node PROJ-1: already claimed"],
  ["blocked", "blocked", "NODE_BLOCKED", "node PROJ-1: node blocked"],
  ["open", "done", "INVALID_TRANSITION", "cannot claim node PROJ-1 in done status: invalid transition <now>"],
];

it.each(refused)("claim from %s with server state %s shows %s", async (from, current, code, message) => {
  const { writes, replies } = transport(from, current);
  render(<View />);
  await choose("in_progress");
  await waitFor(() => expect(replies).toHaveLength(1));
  const [reply] = replies;
  if (!reply) throw new Error("No claim response");
  expect(reply.status).toBe(409);
  expect(await reply.json()).toEqual({ error: { code, message } });
  expect(writes).toEqual([expect.objectContaining({ url: path + "/claim", actor: "web-user" })]);
  expect(await screen.findByRole("alert")).toHaveTextContent("Status not changed: " + message);
  expect(screen.getByTestId("status-badge")).toHaveTextContent(from.toUpperCase());
});

it("identifies changing requests only, including bodyless writes", async () => {
  const calls: [string | undefined, string | null, string | null][] = [];
  vi.stubGlobal("fetch", async (_url: string, init: RequestInit) => {
    const h = new Headers(init.headers);
    calls.push([init.method, h.get("X-Agent-ID"), h.get("X-Requested-With")]);
    return new Response(null, { status: 204 });
  });
  await get("/sample");
  await post("/sample");
  await put("/sample", {});
  await patch("/sample", {});
  await del("/sample");
  expect(calls).toEqual([
    ["GET", null, "mtix"],
    ["POST", "web-user", "mtix"],
    ["PUT", "web-user", "mtix"],
    ["PATCH", "web-user", "mtix"],
    ["DELETE", "web-user", "mtix"],
  ]);
});
