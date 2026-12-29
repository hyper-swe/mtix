/** Component tests for the section 2 mockup flows (MTIX-219.20 acceptance 1), on the real REST client against a stub server. */
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { DecisionsView } from "../DecisionsView";
import { envelope, makeCard, stubServer, type Call } from "./testkit";
import type { DecisionCard } from "../types";

function serve(cards: DecisionCard[], extra: Partial<ReturnType<typeof envelope>> = {}, write?: (c: Call) => [number, unknown]) {
  return stubServer((c) => {
    if (c.method === "POST" && write) return write(c);
    if (c.method === "POST") return [201, { id: "x", event_id: "e", state: "answered", idempotent: false }];
    const one = /\/decisions\/([^/?]+)$/.exec(c.url);
    if (one) return [200, cards.find((k) => k.id === one[1] || k.short_id === one[1]) ?? cards[0]];
    return [200, envelope(cards, extra)];
  });
}
const view = (s: ReturnType<typeof serve>, props = {}) => render(<DecisionsView client={s.client} transport="poll" {...props} />);
const c = (id: string, over: Partial<DecisionCard> = {}) => makeCard({ id, short_id: `d-${id}`, question: `Q ${id}?`, ...over });

describe("list (section 2.1)", () => {
  it("renders articles labelled by question, sorted conflicted first, with state words", async () => {
    const s = serve([c("old", { raised_at: "2026-10-28T00:00:00Z", deadline: "2026-12-01T00:00:00Z" }),
      c("late", { deadline: "2026-10-30T06:00:00Z", raised_at: "2026-10-29T00:00:00Z" }),
      c("clash", { state: "conflicted", raised_at: "2026-10-30T08:00:00Z" })]);
    view(s);
    const list = await screen.findByRole("list", { name: "Open decisions" });
    const articles = within(list).getAllByRole("article");
    expect(articles.map((a) => a.getAttribute("data-testid"))).toEqual(["card-d-clash", "card-d-late", "card-d-old"]);
    expect(within(articles[0] as HTMLElement).getByText(/CONFLICTED/)).toBeInTheDocument();
    expect(within(articles[1] as HTMLElement).getByText(/OVERDUE by 3h/)).toBeInTheDocument();
    expect(within(articles[2] as HTMLElement).getByRole("heading", { name: "Q old?" })).toBeInTheDocument();
  });

  it("shows closed, attention, set aside, decided-for-you, legacy and history sections", async () => {
    const s = serve([c("cl", { state: "withdrawn", view_flags: ["closed_without_your_answer"] }), c("at", { view_flags: ["needs_attention"] }),
      c("as", { view_flags: ["set_aside"] }), c("done", { state: "applied" })],
    { legacy: [{ node_id: "MTIX-1", author: "user-1", at: "2026-10-01T00:00:00Z", text: "DECISION NEEDED: x", reply_hint: "reply with mtix comment" }], synced_at: "2026-10-30T09:14:32Z" });
    view(s);
    expect(await screen.findByRole("heading", { name: /Closed without your answer \(1\)/ })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /Needs attention \(1\)/ })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /Set aside \(1\)/ })).toBeInTheDocument();
    expect(screen.getByText(/read-only \(1\)/)).toBeInTheDocument();
    expect(screen.getByText(/last synced/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /History \(1\)/ }));
    expect(within(screen.getByRole("list", { name: "History" })).getByText("Q done?")).toBeInTheDocument();
  });

  it("filters by key prefix on the client", async () => {
    const s = serve([c("a", { key: "run-1/x" }), c("b", { key: "other" })]);
    view(s, { filterKeyPrefix: "run-" });
    expect(await screen.findByText("Q a?")).toBeInTheDocument();
    expect(screen.queryByText("Q b?")).toBeNull();
  });

  it("opens a card with Enter on the focused article and reports the id", async () => {
    const opened: string[] = [];
    const s = serve([c("a")]);
    view(s, { onOpen: (id: string) => opened.push(id) });
    const art = await screen.findByTestId("card-d-a");
    fireEvent.keyDown(art, { key: "Enter" });
    expect(opened).toEqual(["a"]);
    expect(await screen.findByRole("heading", { level: 2, name: "Q a?" })).toBeInTheDocument();
  });

  it("does not reorder under the reader: new cards wait behind a show button", async () => {
    let cards = [c("a", { raised_at: "2026-10-28T00:00:00Z" })];
    const s = stubServer(() => [200, envelope(cards)]);
    render(<DecisionsView client={s.client} transport="poll" pollInterval={2} />);
    await screen.findByText("Q a?");
    cards = [c("z", { raised_at: "2026-10-01T00:00:00Z" }), ...cards];
    await act(async () => { await new Promise((r) => setTimeout(r, 2100)); });
    expect(screen.queryByText("Q z?")).toBeNull();
    fireEvent.click(await screen.findByRole("button", { name: "1 new, show" }));
    expect(await screen.findByText("Q z?")).toBeInTheDocument();
  }, 10000);

  it("announces a conflicted card once in a polite live region", async () => {
    const s = serve([c("x", { state: "conflicted" })]);
    view(s);
    await waitFor(() => expect(screen.getByTestId("live-region")).toHaveTextContent("1 conflicted decision: d-x"));
    expect(screen.getByTestId("live-region")).toHaveAttribute("aria-live", "polite");
  });

  it("shows a refresh error without dropping the list", async () => {
    let fail = false;
    const s = stubServer(() => (fail ? [500, { error: { code: "INTERNAL", message: "boom" } }] : [200, envelope([c("a")])]));
    render(<DecisionsView client={s.client} transport="poll" pollInterval={2} />);
    await screen.findByText("Q a?");
    fail = true;
    await act(async () => { await new Promise((r) => setTimeout(r, 2100)); });
    expect(await screen.findByRole("alert")).toHaveTextContent("boom");
    expect(screen.getByText("Q a?")).toBeInTheDocument();
  }, 10000);
});

describe("card detail and answer form (section 2.2)", () => {
  const withLink = () => c("a", { links: [{ kind: "review", url: "http://127.0.0.1:7300/r", label: "Review page", required: true, open_before_answer: true },
    { kind: "pr", url: "https://forge.test/o/r/pull/301", label: "PR #301" }] });
  const open = async (s: ReturnType<typeof serve>) => { view(s, { mode: "card", decisionId: "a" }); await screen.findByRole("heading", { level: 2 }); };

  it("pre-selects nothing, groups options in a fieldset, labels the asker's words", async () => {
    await open(serve([c("a")]));
    const group = screen.getByRole("group", { name: "Options (3)" });
    expect(within(group).getAllByRole("radio")).toHaveLength(3);
    within(group).getAllByRole("radio").forEach((r) => expect(r).not.toBeChecked());
    const first = within(group).getByRole("radio", { name: "approve" });
    expect(first).toHaveAccessibleDescription(/Recommended by the asker/);
    expect(screen.getByRole("region", { name: "Recommendation" })).toHaveTextContent(/approve.*all criteria met/);
    fireEvent.click(screen.getByText(/If chosen: Merge into local main\./));
    expect(first).toBeChecked();
    expect(screen.getByText(/Input required: text/)).toBeInTheDocument();
  });

  it("keeps Send focusable but aria-disabled with the reason as text until an option is chosen", async () => {
    await open(serve([c("a")]));
    const send = screen.getByRole("button", { name: "Send answer" });
    expect(send).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByText(/unavailable: choose an option first/)).toBeInTheDocument();
    send.focus();
    expect(send).toHaveFocus();
    fireEvent.click(send);
    expect(screen.queryByRole("group", { name: "Confirm answer" })).toBeNull();
  });

  it.each([
    ["directive", /enter the required input \(text\)/],
    ["decline", /a note is required/],
  ])("blocks %s until its typed input or note is given", async (opt, why) => {
    await open(serve([c("a")]));
    fireEvent.click(screen.getByRole("radio", { name: opt }));
    expect(screen.getByText(why)).toBeInTheDocument();
  });

  it("holds Send until the open_before_answer review link has been opened", async () => {
    await open(serve([withLink()]));
    fireEvent.click(screen.getByRole("radio", { name: "approve" }));
    expect(screen.getByText(/open the required review page first/)).toBeInTheDocument();
    expect(screen.getByText(/★ Review page \(required\)/)).toBeInTheDocument();
    expect(screen.getByText("127.0.0.1:7300")).toBeInTheDocument();
    const link = screen.getByRole("link", { name: /open Review page at 127.0.0.1:7300/ });
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    fireEvent.click(link);
    expect(screen.queryByText(/open the required review page first/)).toBeNull();
  });

  it("asks for confirmation that repeats id, question, asker, option and input, then posts once with opened links", async () => {
    const s = serve([withLink()]);
    await open(s);
    fireEvent.click(screen.getByRole("radio", { name: "directive" }));
    fireEvent.change(screen.getByLabelText("Input"), { target: { value: "run one more round" } });
    fireEvent.click(screen.getByRole("link", { name: /Review page/ }));
    fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
    const confirm = screen.getByRole("group", { name: "Confirm answer" });
    expect(confirm).toHaveTextContent("Send 'directive' (run one more round) on d-a 'Q a?' to hyperswe-1a2b3c4d5e6f as founder?");
    fireEvent.click(within(confirm).getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(s.calls.filter((k) => k.method === "POST")).toHaveLength(1));
    const post = s.calls.find((k) => k.method === "POST") as Call;
    expect(post.url).toBe("/api/v1/decisions/a/answers");
    expect(post.body).toMatchObject({ option: "directive", input_value: "run one more round", opened_links: ["http://127.0.0.1:7300/r"] });
    expect((post.body as { request_key: string }).request_key).toMatch(/.+/);
  });

  it("sends with Ctrl+Enter into the confirmation step", async () => {
    await open(serve([c("a")]));
    fireEvent.click(screen.getByRole("radio", { name: "approve" }));
    fireEvent.keyDown(screen.getByRole("form", { name: "Answer" }), { key: "Enter", ctrlKey: true });
    expect(screen.getByRole("group", { name: "Confirm answer" })).toBeInTheDocument();
  });

  it("shows a server refusal in an alert with its code and fix, focused", async () => {
    const s = serve([c("a")], {}, () => [401, { error: { code: "SESSION_REQUIRED", message: "a web answer session is required", fix: "run mtix decisions open" } }]);
    await open(s);
    fireEvent.click(screen.getByRole("radio", { name: "approve" }));
    fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
    const alert = await screen.findByTestId("answer-error");
    expect(alert).toHaveTextContent("SESSION_REQUIRED");
    expect(alert).toHaveTextContent("Fix: run mtix decisions open");
    await waitFor(() => expect(alert).toHaveFocus());
  });

  it("keeps Send unavailable without a session and gives no speculative command", async () => {
    const s = stubServer((cl) => (/decisions(?:\?|$)/.test(cl.url) ? [200, envelope([c("a")], { viewer: undefined })] : [200, c("a")]));
    view(s, { mode: "card", decisionId: "a" });
    await screen.findByRole("heading", { level: 2 });
    fireEvent.click(screen.getByRole("radio", { name: "approve" }));
    expect(screen.getByRole("button", { name: "Send answer" })).toHaveAccessibleDescription(/cannot answer here/i);
    expect(screen.queryByText(/mtix decisions open/)).toBeNull();
  });

  it("reports an answered id to the host and refreshes", async () => {
    const answered: string[] = [];
    const s = serve([c("a")]);
    view(s, { mode: "card", decisionId: "a", onAnswered: (id: string) => answered.push(id) });
    await screen.findByRole("heading", { level: 2 });
    fireEvent.click(screen.getByRole("radio", { name: "approve" }));
    fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(answered).toEqual(["a"]));
  });
});

describe("conflicted card and history timeline (section 2.3)", () => {
  const ans = (id: string, option: string, by: string, status: "pinned" | "agreeing" | "conflicting" | "refused") =>
    ({ id, option, input_value: null, note: "", decider: { id: by, kind: "user" }, channel: "web", at: "2026-10-29T09:12:00Z", status });
  it("lists each conflicting answer with decider, channel and time", async () => {
    const card = c("a", { state: "conflicted", answers: [ans("e1", "keep", "founder", "conflicting"), ans("e2", "drop", "vm2", "conflicting")],
      timeline: [{ event_id: "e1", kind: "answer", author: "founder", at: "2026-10-29T09:12:00Z" }, { event_id: "e2", kind: "answer", author: "vm2" }] });
    const s = serve([card]);
    view(s, { mode: "card", decisionId: "a" });
    const panel = await screen.findByRole("region", { name: "Conflicting answers" });
    expect(within(panel).getByText(/keep by founder · user · web/)).toBeInTheDocument();
    expect(within(panel).getByText(/drop by vm2/)).toBeInTheDocument();
    expect(within(panel).getByText(/The asker must not act until this is resolved/)).toBeInTheDocument();
    const tl = screen.getByRole("region", { name: "Timeline" });
    expect(within(tl).getAllByRole("listitem")).toHaveLength(2);
  });

  it("shows the applied outcome receipt as declared by the asker and no verdict", async () => {
    const card = c("a", { state: "applied", outcome: { answer: "e1", result: "applied", receipt: { ledger: "hyperswe-loop", seq: 412 } } });
    view(serve([card]), { mode: "card", decisionId: "a" });
    expect(await screen.findByText(/receipt \(declared by the asker\)/)).toBeInTheDocument();
    expect(screen.queryByText(/PASS|FAIL/)).toBeNull();
  });

  it("acknowledges a card closed without your answer", async () => {
    const s = serve([c("a", { state: "withdrawn", view_flags: ["closed_without_your_answer"] })]);
    view(s, { mode: "card", decisionId: "a" });
    fireEvent.click(await screen.findByRole("button", { name: "Acknowledge" }));
    await waitFor(() => expect(s.calls.some((k) => k.url.endsWith("/a/ack-closed"))).toBe(true));
  });
});

it("shows the refusal text even without a code", async () => {
  const refusal = JSON.parse('{"text":"Check the selected release"}');
  const card = makeCard({ outcome: { answer: "a", result: "refused", refusal } });
  view(serve([card]), { mode: "card", decisionId: card.id });
  expect(await screen.findByText(/refused: Check the selected release/)).toBeVisible();
});

it("names and opens both rows when their short ids collide", async () => {
  const pair = [1, 2].map(n => makeCard({ id: "0192f3a0-0000-7000-8000-00000000000" + n, question: "Choice " + n }));
  const s = serve([...pair, c("single")]);
  view(s);
  for (const card of pair) {
    const row = await screen.findByRole("article", { name: card.question });
    expect(screen.getByTestId("card-" + card.id)).toBe(row);
    expect(screen.getByRole("button", { name: "Open d-single" })).toBeVisible();
    fireEvent.click(within(row).getByRole("button", { name: "Open " + card.short_id + " (" + card.id + ")" }));
    expect(await screen.findByRole("heading", { level: 2, name: card.question })).toBeVisible();
    expect(s.calls.some(call => call.url.endsWith("/" + card.id))).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Back to list" }));
    await waitFor(() => expect(screen.getByRole("article", { name: card.question })).toHaveFocus());
  }
});

it("offers a terminal answer command only without a viewer and only with a safe id", async () => {
  for (const id of [makeCard().id, "bad; echo unsafe", makeCard().id + "\n"]) {
    const card = makeCard({ id });
    const s = serve([card], { viewer: undefined });
    const page = view(s);
    fireEvent.click(await screen.findByRole("button", { name: "Open " + card.short_id }));
    const send = await screen.findByRole("button", { name: "Send answer" });
    expect(send).toHaveAttribute("aria-disabled", "true");
    const suffix = id === makeCard().id ? " " + id : "";
    expect(send).toHaveAccessibleDescription("unavailable: You cannot answer here without a session; in a terminal, use mtix decisions answer" + suffix + ".");
    page.unmount();
  }
  const card = makeCard();
  view(serve([card]), { mode: "card", decisionId: card.id });
  await screen.findByRole("button", { name: "Send answer" });
  expect(screen.queryByText(/mtix decisions answer/)).toBeNull();
});
