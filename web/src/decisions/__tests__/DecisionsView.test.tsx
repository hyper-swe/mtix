/** Component tests for the section 2 mockup flows (MTIX-219.20 acceptance 1), on the real REST client against a stub server. */
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { DecisionsView } from "../DecisionsView";
import { visibleCopy, envelope, makeCard, stubServer, type Call } from "./testkit";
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

  it("keeps attention visible on a collapsed section without duplicating cards", async () => {
    view(serve([c("both", { state: "answered", view_flags: ["set_aside", "needs_attention"] })]));
    const section = await screen.findByRole("region", { name: "Set aside" });
    expect(within(section).getByText("Also needs attention: 1")).toBeInTheDocument();
    expect(within(section).getByText(/set aside locally/i)).toBeInTheDocument();
    fireEvent.click(within(section).getByRole("button", { name: "Show Set aside" }));
    expect(screen.getAllByRole("article")).toHaveLength(1);
    expect(screen.getByRole("article")).toHaveAccessibleDescription(/Needs attention/);
  });

  it("filters by key prefix on the client", async () => {
    const s = serve([c("a", { key: "run-1/x" }), c("b", { key: "other" })]);
    view(s, { filterKeyPrefix: "run-" });
    expect(await screen.findByText("Q a?")).toBeInTheDocument();
    expect(screen.queryByText("Q b?")).toBeNull();
  });

  it.each(["question", "background", "control"])("opens exactly once from the row %s", async target => {
    const opened: string[] = [];
    view(serve([c("a")]), { onOpen: (id: string) => opened.push(id) });
    const row = await screen.findByTestId("card-d-a");
    const control = within(row).getByRole("button", { name: "Open d-a" });
    expect(control.tabIndex).toBe(0);
    expect(row.tabIndex).toBe(-1);
    fireEvent.click(target === "control" ? control : target === "question" ? within(row).getByText("Q a?") : row);
    expect(opened).toEqual(["a"]);
  });

  it("opens a card with Enter on the focused article and reports the id", async () => {
    const opened: string[] = [];
    const s = serve([c("a")]);
    view(s, { onOpen: (id: string) => opened.push(id) });
    const art = await screen.findByTestId("card-d-a");
    fireEvent.keyDown(art, { key: "Enter" });
    expect(opened).toEqual(["a"]);
    expect(await screen.findByRole("heading", { level: 2, name: "Start of question from asker: Q a? End of question from asker." })).toBeInTheDocument();
  });

  it("does not reorder under the reader: new cards wait behind a show button", async () => {
    let cards = [c("a", { raised_at: "2026-10-28T00:00:00Z" })];
    const s = stubServer(() => [200, envelope(cards)]);
    vi.useFakeTimers();
    try {
      render(<DecisionsView client={s.client} transport="poll" pollInterval={2} />);
      await act(async () => { await vi.advanceTimersByTimeAsync(0); });
      expect(screen.getByText("Q a?")).toBeInTheDocument();
      cards = [c("z", { state: "conflicted", raised_at: "2026-10-01T00:00:00Z" }), ...cards];
      await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
      expect(screen.queryByText("Q z?")).toBeNull();
      const live = within(screen.getByTestId("live-region"));
      expect(live.getByText("1 new decision").tagName).toBe("P");
      expect(live.getByText(/1 conflicted decision: d-z/).tagName).toBe("P");
      fireEvent.click(screen.getByRole("button", { name: "1 new, show" }));
      expect(screen.getByText("Q z?")).toBeInTheDocument();
      cards = [c("b"), c("c"), ...cards];
      await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
      expect(live.getByText("2 new decisions").tagName).toBe("P");
      expect(live.queryByText("1 new decision")).toBeNull();
    } finally { vi.useRealTimers(); }
  });

  it("announces a conflicted card once in a polite live region", async () => {
    const s = serve([c("x", { state: "conflicted" })]);
    view(s);
    await waitFor(() => expect(screen.getByTestId("live-region")).toHaveTextContent("1 conflicted decision: d-x"));
    expect(screen.getByTestId("live-region")).toHaveAttribute("aria-live", "polite");
  });

  it("shows a refresh error without dropping the list", async () => {
    let fail = false;
    const s = stubServer(() => (fail ? [500, { error: { code: "INTERNAL", message: "boom" } }] : [200, envelope([c("a")])]));
    vi.useFakeTimers();
    try {
      render(<DecisionsView client={s.client} transport="poll" pollInterval={2} />);
      await act(async () => { await vi.advanceTimersByTimeAsync(0); });
      expect(screen.getByText("Q a?")).toBeInTheDocument();
      fail = true;
      await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
      expect(screen.getByRole("alert")).toHaveTextContent("boom");
      expect(screen.getByText("Q a?")).toBeInTheDocument();
    } finally { vi.useRealTimers(); }
  });
});

describe("card detail and answer form (section 2.2)", () => {
  const withLink = () => c("a", { links: [{ kind: "review", url: "http://127.0.0.1:7300/r", label: "Review page", required: true, open_before_answer: true },
    { kind: "pr", url: "https://forge.test/o/r/pull/301", label: "PR #301" }] });
  const open = async (s: ReturnType<typeof serve>) => { view(s, { mode: "card", decisionId: "a" }); await screen.findByRole("heading", { level: 2 }); };

  it("sends just the note for a question with no options and no extra choice stop", async () => {
    const s = serve([c("a", { options: [], recommend: null })]);
    await open(s);
    expect(screen.queryByRole("button", { name: "My own answer" })).toBeNull();
    const editor = screen.getByRole("textbox", { name: /Note.*required/ });
    expect(screen.getByText("Send answer")).toHaveAttribute("aria-disabled", "true");
    fireEvent.change(editor, { target: { value: "On Friday" } });
    fireEvent.click(screen.getByText("Send answer"));
    const review = screen.getByRole("group", { name: "Confirm answer" });
    expect(review).toHaveTextContent("On Friday");
    expect(review).not.toHaveTextContent("own answer");
    fireEvent.click(within(review).getByText("Confirm"));
    expect(await screen.findByText(/Answer sent:/)).toHaveTextContent(/Free text.*On Friday/);
    const body = s.calls.find(k => k.method === "POST")?.body;
    expect(body).toMatchObject({ note: "On Friday" });
    for (const key of ["option", "input_value", "own_answer"]) expect(body).not.toHaveProperty(key);
  });

  it("reviews my own words separately, without an option, its input or an old note", async () => {
    const s = serve([withLink()]);
    await open(s);
    fireEvent.click(screen.getByRole("radio", { name: /from asker: directive End of option/ }));
    fireEvent.change(screen.getByLabelText("Input"), { target: { value: "old input" } });
    fireEvent.change(screen.getByRole("textbox", { name: /Note/ }), { target: { value: "old note" } });
    const own = screen.getByRole("button", { name: "My own answer" });
    fireEvent.click(own);
    expect(own).toHaveAttribute("aria-pressed", "true");
    const words = screen.getByRole("textbox", { name: /My own answer.*required/ });
    expect(words).toHaveFocus();
    expect(words).toHaveValue("");
    expect(screen.getByText(/open the required review page first/)).toBeVisible();
    fireEvent.click(screen.getByRole("link", { name: /Review page/ }));
    fireEvent.change(words, { target: { value: "   " } });
    expect(screen.getByText("Send answer")).toHaveAttribute("aria-disabled", "true");
    fireEvent.change(words, { target: { value: "Wait until Friday" } });
    fireEvent.keyDown(words, { key: "Enter", ctrlKey: true });
    const confirm = screen.getByRole("group", { name: "Confirm answer" });
    expect(confirm).toHaveTextContent("own answer, none of the listed options");
    expect(confirm).toHaveTextContent("Wait until Friday");
    expect(confirm).not.toHaveTextContent(/old input|old note|directive/);
    fireEvent.click(within(confirm).getByText("Confirm"));
    expect(await screen.findByText(/Answer sent:/)).toHaveTextContent(/Own answer.*Wait until Friday/);
    const posts = s.calls.filter(k => k.method === "POST");
    expect(posts).toHaveLength(1);
    expect(posts[0]?.body).toMatchObject({ own_answer: true, note: "Wait until Friday" });
    expect(posts[0]?.body).not.toHaveProperty("option");
    expect(posts[0]?.body).not.toHaveProperty("input_value");
  });

  it("never attaches my own words to a listed option after switching", async () => {
    await open(serve([c("a")]));
    fireEvent.click(screen.getByRole("button", { name: "My own answer" }));
    fireEvent.change(screen.getByRole("textbox"), { target: { value: "Other plan" } });
    fireEvent.click(screen.getByText("Send answer"));
    fireEvent.click(screen.getByRole("radio", { name: /from asker: approve End of option/ }));
    expect(screen.queryByRole("group", { name: "Confirm answer" })).toBeNull();
    expect(screen.getByRole("textbox")).toHaveValue("");
    fireEvent.click(screen.getByText("Send answer"));
    expect(screen.getByRole("group", { name: "Confirm answer" })).not.toHaveTextContent("Other plan");
  });

  it("pre-selects nothing, groups options in a fieldset, labels the asker's words", async () => {
    await open(serve([c("a")]));
    const group = screen.getByRole("group", { name: "Options (3)" });
    expect(within(group).getAllByRole("radio")).toHaveLength(3);
    within(group).getAllByRole("radio").forEach((r) => expect(r).not.toBeChecked());
    const first = within(group).getByRole("radio", { name: /from asker: approve End of option/ });
    expect(first).toHaveAccessibleDescription(/Recommended by the asker/);
    expect(screen.getByRole("region", { name: "Recommendation" })).toHaveTextContent(/approve.*all criteria met/);
    const consequence = screen.getByText("Merge into local main.");
    expect(visibleCopy(consequence.parentElement)).toContain("If chosen: Merge into local main.");
    fireEvent.click(consequence);
    expect(first).toBeChecked();
    expect(visibleCopy(screen.getByText(/Input required:/))).toContain("Input required: text");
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
    fireEvent.click(screen.getByRole("radio", { name: new RegExp("from asker: " + opt + " End of option") }));
    expect(screen.getByText(why)).toBeInTheDocument();
  });

  it("holds Send until the open_before_answer review link has been opened", async () => {
    await open(serve([withLink()]));
    fireEvent.click(screen.getByRole("radio", { name: /from asker: approve End of option/ }));
    expect(screen.getByText(/open the required review page first/)).toBeInTheDocument();
    expect(visibleCopy(screen.getByText("Review page").closest("li"))).toContain("★ Review page (required)");
    expect(screen.getByText("127.0.0.1:7300")).toBeInTheDocument();
    const link = screen.getByRole("link", { name: /open Start of link label from asker: Review page End of link label from asker\. at 127.0.0.1:7300/ });
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    fireEvent.click(link);
    expect(screen.queryByText(/open the required review page first/)).toBeNull();
  });

  it("asks for confirmation that repeats id, question, asker, option and input, then posts once with opened links", async () => {
    const s = serve([withLink()]);
    await open(s);
    fireEvent.click(screen.getByRole("radio", { name: /from asker: directive End of option/ }));
    fireEvent.change(screen.getByLabelText("Input"), { target: { value: "run one more round" } });
    fireEvent.click(screen.getByRole("link", { name: /Review page/ }));
    fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
    const confirm = screen.getByRole("group", { name: "Confirm answer" });
    expect(visibleCopy(confirm)).toContain("Send 'directive' (run one more round) on d-a 'Q a?' to hyperswe-1a2b3c4d5e6f as founder?");
    fireEvent.click(within(confirm).getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(s.calls.filter((k) => k.method === "POST")).toHaveLength(1));
    const post = s.calls.find((k) => k.method === "POST") as Call;
    expect(post.url).toBe("/api/v1/decisions/a/answers");
    expect(post.body).toMatchObject({ option: "directive", input_value: "run one more round", opened_links: ["http://127.0.0.1:7300/r"] });
    expect(post.body).not.toHaveProperty("own_answer");
    expect((post.body as { request_key: string }).request_key).toMatch(/.+/);
    const sent = await screen.findByText(/Answer sent:/);
    expect(sent).toHaveTextContent("directive");
    expect(sent.querySelector("time")).toHaveAttribute("title");
    const button = screen.getByRole("button", { name: "Send answer" });
    expect(button).toHaveAttribute("aria-disabled", "true");
    fireEvent.click(button);
    expect(screen.queryByText("Confirm")).toBeNull();
  });

  it("sends with Ctrl+Enter into the confirmation step", async () => {
    await open(serve([c("a")]));
    fireEvent.click(screen.getByRole("radio", { name: /from asker: approve End of option/ }));
    fireEvent.keyDown(screen.getByRole("form", { name: "Answer" }), { key: "Enter", ctrlKey: true });
    expect(screen.getByRole("group", { name: "Confirm answer" })).toBeInTheDocument();
  });

  it("shows a server refusal in an alert with its code and fix, focused", async () => {
    const s = serve([c("a")], {}, () => [401, { error: { code: "SESSION_REQUIRED", message: "a web answer session is required", fix: "run mtix decisions open" } }]);
    await open(s);
    fireEvent.change(screen.getByRole("textbox"), { target: { value: "Keep this note" } });
    fireEvent.click(screen.getByRole("radio", { name: /from asker: approve End of option/ }));
    fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
    const alert = await screen.findByTestId("answer-error");
    expect(alert).toHaveTextContent("SESSION_REQUIRED");
    expect(screen.getByRole("textbox")).toHaveValue("Keep this note");
    expect(alert).toHaveTextContent("Fix: run mtix decisions open");
    await waitFor(() => expect(alert).toHaveFocus());
  });

  it("keeps Send unavailable without a session and gives no speculative command", async () => {
    const s = stubServer((cl) => (/decisions(?:\?|$)/.test(cl.url) ? [200, envelope([c("a")], { viewer: undefined })] : [200, c("a")]));
    view(s, { mode: "card", decisionId: "a" });
    await screen.findByRole("heading", { level: 2 });
    fireEvent.click(screen.getByRole("radio", { name: /from asker: approve End of option/ }));
    expect(screen.getByRole("button", { name: "Send answer" })).toHaveAccessibleDescription(/cannot answer here/i);
    expect(screen.queryByText(/mtix decisions open/)).toBeNull();
  });

  it("reports an answered id to the host and refreshes", async () => {
    const answered: string[] = [];
    const s = serve([c("a")]);
    view(s, { mode: "card", decisionId: "a", onAnswered: (id: string) => answered.push(id) });
    await screen.findByRole("heading", { level: 2 });
    fireEvent.click(screen.getByRole("radio", { name: /from asker: approve End of option/ }));
    fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(answered).toEqual(["a"]));
  });
});

it("renders safe, horizontally scrollable context tables", async () => {
  view(serve([c("a", { context: "| Name | Result |\n| --- | --- |\n| **Test** | <script>bad()</script> |" })]), { mode: "card", decisionId: "a" });
  expect(await screen.findByText("The asker gave no short summary.")).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Read more context" }));
  const table = await screen.findByRole("table");
  expect(within(table).getByRole("columnheader", { name: "Result" })).toBeVisible();
  expect(table.querySelector("strong")).toHaveTextContent("Test");
  expect(table.querySelector("script")).toBeNull();
  expect(table.parentElement).toHaveClass("mtix-d-table");
});

it("shows a local date and age with the exact timestamp available", async () => {
  const stamp = "2026-10-29T08:00:00Z";
  view(serve([c("a", { raised_at: stamp })]), { mode: "card", decisionId: "a" });
  const time = await screen.findByTitle(stamp);
  expect(time).toHaveAttribute("datetime", stamp);
  expect(time.textContent).toContain(new Date(stamp).toLocaleString());
  expect(time).toHaveTextContent(/ago/);
});

describe("conflicted card and history timeline (section 2.3)", () => {
  const ans = (id: string, option: string, by: string, status: "pinned" | "agreeing" | "conflicting" | "refused") =>
    ({ id, option, answer_form: "option" as const, input_value: null, note: "", decider: { id: by, kind: "user" }, channel: "web", at: "2026-10-29T09:12:00Z", status });
  it("lists each conflicting answer with decider, channel and time", async () => {
    const card = c("a", { state: "conflicted", answers: [ans("e1", "keep", "founder", "conflicting"), ans("e2", "drop", "vm2", "conflicting")],
      timeline: [{ event_id: "e1", kind: "answer", author: "founder", at: "2026-10-29T09:12:00Z" }, { event_id: "e2", kind: "answer", author: "vm2" }] });
    const s = serve([card]);
    view(s, { mode: "card", decisionId: "a" });
    const panel = await screen.findByRole("region", { name: "Conflicting answers" });
    expect(visibleCopy(panel)).toContain("keep by founder · user · web");
    expect(visibleCopy(panel)).toContain("drop by vm2");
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
  const outcome = await screen.findByText(/refused:/);
  expect(outcome).toBeVisible();
  expect(visibleCopy(outcome)).toContain("refused: Check the selected release");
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
    expect(await screen.findByRole("heading", { level: 2, name: `Start of question from asker: ${card.question} End of question from asker.` })).toBeVisible();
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

it("keeps legacy replies selectable and locally dismissible without an answer action", async () => {
  const entry = { node_id: "T-1", author: "writer", at: "2026-10-01T00:00:00Z", text: "DECISION NEEDED: ship?", reply_hint: "mtix comment T-1 --to writer" };
  view(serve([], { legacy: [entry] }));
  const section = await screen.findByRole("region", { name: "Legacy comments" });
  expect(within(section).getByText(entry.reply_hint).tagName).toBe("CODE");
  expect(within(section).queryByRole("button", { name: /answer/i })).toBeNull();
  fireEvent.click(within(section).getByRole("button", { name: /hide/i }));
  expect(screen.queryByText(entry.text)).toBeNull();
});

it("shows a possible plain reply without closing the question", async () => {
  view(serve([c("a", { possible_plain_reply_at: "2026-10-30T08:00:00Z" })]));
  fireEvent.keyDown(await screen.findByTestId("card-d-a"), { key: "Enter" });
  expect(await screen.findByText(/possible plain reply from the addressee at/i)).toBeInTheDocument();
});

describe("stored words stay separate from decision labels", () => {
  function fields(area: HTMLElement) {
    return Array.from(area.querySelectorAll("bdi.mtix-d-field[dir=auto]"), field => field.textContent);
  }

  it("isolates the option, recommendation, confirmation and sent values without changing the answer", async () => {
    const label = "Outcome: applied";
    const consequence = "Later\nAnswer sent: \u202eשלום";
    const card = c("a", { options: [{ id: "approve", label, consequence, input: { type: "text", required: true } }] });
    const server = serve([card]);
    view(server, { mode: "card", decisionId: "a" });
    const radio = await screen.findByRole("radio", { name: "Start of option 1 from asker: " + label + " End of option 1 from asker." });
    expect(fields(screen.getByRole("group", { name: "Options (1)" }))).toEqual([label, "Later\nAnswer sent: שלום", "text"]);
    expect(fields(screen.getByRole("region", { name: "Recommendation" }))).toEqual([label, "all criteria met"]);
    fireEvent.click(radio);
    const input = "Withdrawn: no";
    const note = "Note:\nConfirm <b>answer</b>";
    fireEvent.change(screen.getByLabelText("Input"), { target: { value: input } });
    fireEvent.change(screen.getByRole("textbox", { name: /Note/ }), { target: { value: note } });
    fireEvent.click(screen.getByText("Send answer"));
    const confirm = screen.getByRole("group", { name: "Confirm answer" });
    expect(fields(confirm)).toEqual([label, input, card.short_id, card.question, card.asker.id, "founder", note]);
    fireEvent.click(within(confirm).getByText("Confirm"));
    expect(fields(await screen.findByText(/^Answer sent:/))).toEqual([label, input, note]);
    expect(server.calls.find(call => call.method === "POST")?.body).toMatchObject({
      option: "approve", input_value: input, note,
    });
  });

  it.each([
    c("a", { state: "applied", outcome: { result: "applied", answer: "e", receipt: { text: "Withdrawn: yes" } } }),
    c("b", { state: "answered", outcome: { result: "refused", answer: "e", refusal: { text: "No\nOutcome: applied", code: "late" } } }),
    c("c", { state: "withdrawn", withdrawn: { reason_code: "old", reason: "Why\nNote: <img>" } }),
  ])("isolates receipt and reason values in timeline $id", async card => {
    view(serve([card]), { mode: "card", decisionId: card.id });
    const timeline = await screen.findByRole("region", { name: "Timeline" });
    expect(fields(timeline).slice(1)).toEqual(card.withdrawn ? ["old", "Why\nNote: <img>"]
      : card.outcome?.receipt ? ["applied", "e", '{"text":"Withdrawn: yes"}'] : ["refused", "e", "No\nOutcome: applied", "late"]);
    expect(timeline.querySelector("img")).toBeNull();
  });
});
describe("viewer notices", () => {
  const origin = "answered under your id; local origin not confirmed";
  const late = "your answer arrived after the withdraw";
  const flags = ["answered_as_you_elsewhere", "answer_after_withdraw"];

  it("describes unconfirmed origin on the card without identifying an answer", async () => {
    view(serve([c("a", { state: "answered", view_flags: ["answered_as_you_elsewhere"] })]));
    const row = await screen.findByRole("article");
    expect(row).toHaveTextContent(origin);
    expect(row).not.toHaveTextContent(late);
  });

  it("notes a late answer in inline history without implying unconfirmed origin", async () => {
    view(serve([c("a", { state: "withdrawn", view_flags: ["answer_after_withdraw"] })]));
    fireEvent.click(await screen.findByRole("button", { name: /History \(1\)/ }));
    const row = screen.getByRole("article");
    expect(row).toHaveTextContent(late);
    expect(row).not.toHaveTextContent(origin);
  });

  it("keeps both viewer notices on a closed detail", async () => {
    view(serve([c("a", { state: "withdrawn", view_flags: flags })]), { mode: "card", decisionId: "a" });
    const detail = await screen.findByRole("article");
    expect(detail).toHaveTextContent(origin);
    expect(detail).toHaveTextContent(late);
  });

  it.each(["list", "detail"])("hides stale viewer notices without a viewer in %s", async surface => {
    const card = c("a", { view_flags: flags });
    view(serve([card], { viewer: undefined }), surface === "detail" ? { mode: "card", decisionId: "a" } : {});
    const article = await screen.findByRole("article");
    expect(article).not.toHaveTextContent(origin);
    expect(article).not.toHaveTextContent(late);
  });

  it("does not treat shared flags as viewer notices", async () => {
    view(serve([c("a", { flags })]));
    const row = await screen.findByRole("article");
    expect(row).not.toHaveTextContent(origin);
    expect(row).not.toHaveTextContent(late);
  });
});
