import { describe, expect, it } from "vitest";
import { groupCards, sortCards, stateWord } from "../grouping";
import { NOW, makeCard } from "./testkit";

describe("sortCards (ADR-008 2.1)", () => {
  it("orders conflicted, then overdue, then oldest", () => {
    const oldest = makeCard({ id: "a", short_id: "d-a", raised_at: "2026-10-28T00:00:00Z", deadline: "2026-12-01T00:00:00Z" });
    const newer = makeCard({ id: "b", short_id: "d-b", raised_at: "2026-10-29T00:00:00Z", deadline: "2026-12-01T00:00:00Z" });
    const overdue = makeCard({ id: "c", short_id: "d-c", raised_at: "2026-10-30T00:00:00Z", deadline: "2026-10-30T01:00:00Z" });
    const conflicted = makeCard({ id: "d", short_id: "d-d", state: "conflicted", raised_at: "2026-10-30T08:00:00Z" });
    expect(sortCards([newer, oldest, overdue, conflicted], NOW).map((c) => c.id)).toEqual(["d", "c", "a", "b"]);
  });
});

describe("groupCards", () => {
  const card = (id: string, over: Parameters<typeof makeCard>[0]) => makeCard({ id, short_id: `d-${id}`, ...over });
  it("places each card in exactly one section", () => {
    const cards = [
      card("open", {}),
      card("closed", { state: "withdrawn", view_flags: ["closed_without_your_answer"] }),
      card("attn", { view_flags: ["needs_attention"] }),
      card("aside", { view_flags: ["set_aside"] }),
      card("agent", { state: "answered", effective_answer: { id: "x", option: "a", input_value: null, note: "", decider: { id: "bot", kind: "agent" }, channel: "cli" } }),
      card("done", { state: "applied" }),
      card("waiting", { state: "answered" }),
      card("noOutcome", { state: "answered", requires_outcome: false }),
    ];
    const g = groupCards(cards, NOW);
    expect(g.open.map((c) => c.id).sort()).toEqual(["open", "waiting"]);
    expect(g.closedWithoutYourAnswer.map((c) => c.id)).toEqual(["closed"]);
    expect(g.needsAttention.map((c) => c.id)).toEqual(["attn"]);
    expect(g.setAside.map((c) => c.id)).toEqual(["aside"]);
    expect(g.decidedForYou.map((c) => c.id)).toEqual(["agent"]);
    expect(g.history.map((c) => c.id).sort()).toEqual(["done", "noOutcome"]);
  });
  it("says every state as a word", () => {
    expect(stateWord(makeCard({ state: "conflicted" }))).toBe("CONFLICTED");
    expect(stateWord(makeCard({ state: "answered" }))).toBe("ANSWERED, awaiting outcome");
  });
});
