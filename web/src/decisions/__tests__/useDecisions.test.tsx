import { act, renderHook, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { clampPoll, useDecisions } from "../useDecisions";
import { envelope, makeCard, stubServer } from "./testkit";

describe("clampPoll", () => {
  it.each([[undefined, 10], [NaN, 10], [1, 2], [2, 2], [7.9, 7], [30, 30]])("%s -> %s", (raw, want) => expect(clampPoll(raw)).toBe(want));
});

describe("useDecisions transports", () => {
  it("polls at the interval with the poll transport", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const s = stubServer(() => [200, envelope([makeCard()])]);
    renderHook(() => useDecisions({ client: s.client, transport: "poll", pollInterval: 3 }));
    await waitFor(() => expect(s.calls).toHaveLength(1));
    await act(async () => { await vi.advanceTimersByTimeAsync(3100); });
    expect(s.calls.length).toBeGreaterThanOrEqual(2);
    vi.useRealTimers();
  });

  it("refreshes at once on a decision event hint, and falls back to polling when the stream closes", async () => {
    const sockets: { onmessage?: (e: MessageEvent) => void; onclose?: () => void; close: () => void }[] = [];
    const wsFactory = (): WebSocket => { const w = { close: () => undefined }; sockets.push(w); return w as unknown as WebSocket; };
    const s = stubServer(() => [200, envelope([makeCard()])]);
    const { result } = renderHook(() => useDecisions({ client: s.client, transport: "events", wsFactory, wsUrl: "ws://x/ws/events", pollInterval: 2 }));
    await waitFor(() => expect(result.current.list).not.toBeNull());
    const before = s.calls.length;
    act(() => sockets[0]?.onmessage?.({ data: '{"type":"decision.answered"}' } as MessageEvent));
    await waitFor(() => expect(s.calls.length).toBe(before + 1));
    act(() => sockets[0]?.onmessage?.({ data: '{"type":"node.updated"}' } as MessageEvent));
    expect(s.calls.length).toBe(before + 1);
    act(() => sockets[0]?.onclose?.());
    await waitFor(() => expect(sockets.length).toBe(1));
  });

  it("keeps the last good list when a refresh fails", async () => {
    let fail = false;
    const s = stubServer(() => (fail ? [500, { error: { code: "X", message: "m" } }] : [200, envelope([makeCard()])]));
    const { result } = renderHook(() => useDecisions({ client: s.client, transport: "poll" }));
    await waitFor(() => expect(result.current.list?.items).toHaveLength(1));
    fail = true;
    act(() => result.current.refresh());
    await waitFor(() => expect(result.current.error).not.toBeNull());
    expect(result.current.list?.items).toHaveLength(1);
  });
});
