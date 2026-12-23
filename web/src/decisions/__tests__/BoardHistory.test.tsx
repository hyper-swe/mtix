import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { NavigationProvider, useNavigation } from "../../contexts/NavigationContext";
import { Timeline } from "../CardDetail";
import type { DecisionAnswer, DecisionCard } from "../types";
import { DecisionsPage } from "../DecisionsPage";
import { envelope, makeCard, NOW } from "./testkit";

const answer = { id: "a", decider: { id: "planner", kind: "agent" }, channel: "web", at: NOW,
  note: "Signed off", answer_form: "option" as const, option: "approve", input_value: "April" };
const done = { ...makeCard({ state: "applied", options: [{ id: "approve", label: "Accept the plan" }], effective_answer: answer, answers: [answer],
  outcome: { answer: "a", result: "applied" } }), closed_at: NOW };
const older = { ...makeCard({ id: "older", short_id: "d-older", state: "withdrawn", question: "An older request?", context: "Summary.\n\nMore background.", withdrawn: { reason: "Changed" } }), closed_at: null };
const page = { ...envelope([done]), view: "history", awaiting_outcome: 2, unknown_time_left_out: 0 };

function Board() {
  return useNavigation().view === "decisions" ? <DecisionsPage /> : null;
}
function mount(reply: (query: URLSearchParams) => Response) {
  history.replaceState(null, "", "/decisions/history");
  vi.stubGlobal("WebSocket", undefined);
  vi.stubGlobal("fetch", async (url: string) => {
    const q = new URL(url, location.origin).searchParams;
    if (url.endsWith("/older")) return Response.json(older);
    return q.get("view") === "history" ? reply(q) : Response.json(envelope([done, older, makeCard({ id: "waiting", state: "answered" })]));
  });
  render(<NavigationProvider><Board /></NavigationProvider>);
}
afterEach(() => {
  history.replaceState(null, "", "/");
  vi.unstubAllGlobals();
});

it("quotes an effective own answer and never treats a future form as the recommendation", async () => {
  const own = { ...answer, option: null, input_value: null, answer_form: "own", note: "**Wait** [no](https://example.org)" };
  const future = { ...answer, id: "future", answer_form: "future", note: "No" };
  mount(() => Response.json({ ...page, items: [{ ...done, answers: [own, future], effective_answer: own }] }));
  const row = await screen.findByRole("article");
  expect(row).toHaveTextContent("Own answer, none of the listed options");
  expect(row).toHaveTextContent("Unknown answer form");
  expect(row).not.toHaveTextContent("Accept the plan");
  expect(row.querySelector("blockquote")).toHaveTextContent(own.note);
  expect(row.querySelector("blockquote strong, a[href='https://example.org']")).toBeNull();
});

it("renders answer notes like card detail without loading images or unsafe links", async () => {
  const recorded = { ...answer, note: "**Confirmed** ![image](https://example.org/a) [open](javascript:alert)" };
  mount(() => Response.json({ ...page, items: [{ ...done, answers: [recorded], effective_answer: recorded }] }));
  const row = await screen.findByRole("article");
  expect(screen.getByText("Confirmed").closest("strong")).not.toBeNull();
  expect(row.querySelector("img")).toBeNull();
  expect(Array.from(row.querySelectorAll("a[href]"), link => link.getAttribute("href")))
    .toEqual(["https://example.org/a"]);
  expect(row).toHaveTextContent("Input value:");
});

it("refuses to label the ordinary list as history", async () => {
  mount(() => Response.json(envelope([done])));
  expect(await screen.findByRole("alert")).toHaveTextContent(/no history/i);
  expect(screen.queryByText(done.question ?? "")).toBeNull();
});

it("keeps the first page after a failure and follows cursors past empty pages", async () => {
  let failed = false;
  mount(q => {
    if (q.get("cursor") === "last") return Response.json({ ...page, items: [older] });
    if (!q.has("cursor")) return Response.json({ ...page, next_cursor: "middle" });
    if (!failed) { failed = true; return Response.json({}, { status: 500 }); }
    return Response.json({ ...page, items: [], next_cursor: "last" });
  });
  const first = await screen.findByRole("article");
  for (const value of ["planner", "declared", "Accept the plan (approve)", "April", "Signed off", "applied", "Decided for you"]) {
    expect(first).toHaveTextContent(value);
  }
  expect(screen.getByText(/2 awaiting outcome/)).toBeVisible();
  fireEvent.click(screen.getByText("Load more"));
  expect(await screen.findByRole("alert")).toHaveTextContent(/more decisions/i);
  expect(first).toBeVisible();
  fireEvent.click(screen.getByText("Retry"));
  fireEvent.click(await screen.findByText("Load more"));
  expect(await screen.findByText(/time unknown/i)).toBeVisible();
  expect(screen.getAllByRole("article")[1]).toHaveTextContent("Changed");
  expect(screen.queryByText("Load more")).toBeNull();
});

it("filters by local date, project, state and literal search without changing the page address", async () => {
  let latest = new URLSearchParams();
  mount(q => {
    latest = q;
    return Response.json({ ...page, viewer: undefined, unknown_time_left_out: q.has("since") ? 3 : 0 });
  });
  await screen.findByRole("article");
  expect(screen.queryByText(/Decided for you/)).toBeNull();
  const fill = (name: string, value: string) => fireEvent.change(screen.getByLabelText(name), { target: { value } });
  fill("Search history", "x".repeat(201));
  fireEvent.click(screen.getByText("Apply filters"));
  expect(screen.getByRole("alert")).toHaveTextContent("200");
  fill("Search history", "a%_b");
  fill("Project", "MTIX");
  fill("State", "applied");
  fill("From", "2026-10-30");
  fill("To", "2026-10-31");
  fireEvent.click(screen.getByText("Apply filters"));
  await waitFor(() => expect(latest.get("q")).toBe("a%_b"));
  expect(latest.get("since")).toBe(new Date(2026, 9, 30).toISOString());
  expect(latest.get("until")).toBe(new Date(2026, 9, 31, 23, 59, 59, 999).toISOString());
  expect(latest.get("state")).toBe("applied");
  expect(latest.get("project")).toBe("MTIX");
  expect(await screen.findByText(/3 omitted/)).toBeVisible();
  expect(location.search).toBe("");
});

it("restores the filtered pages, scroll and focused row across back, forward and back", async () => {
  mount(q => Response.json(q.has("cursor") ? { ...page, items: [older] } : { ...page, next_cursor: "more" }));
  await screen.findByRole("article");
  fireEvent.change(screen.getByLabelText("Search history"), { target: { value: "private phrase" } });
  fireEvent.click(screen.getByText("Apply filters"));
  fireEvent.click(await screen.findByText("Load more"));
  const root = screen.getByTestId("decisions-page");
  const button = await screen.findByText("Open d-older");
  root.scrollTop = 84;
  fireEvent.click(button);
  await screen.findByText("Copy link");
  for (const again of [true, false]) {
    history.back();
    const row = await screen.findByText("Open d-older");
    expect(row).toHaveFocus();
    expect(root.scrollTop).toBe(84);
    expect(screen.getByLabelText("Search history")).toHaveValue("private phrase");
    expect(screen.getAllByRole("article")).toHaveLength(2);
    expect(location.href + JSON.stringify(history.state)).not.toContain("private phrase");
    if (again) {
      history.forward();
      await screen.findByText("Copy link");
    }
  }
  fireEvent.click(screen.getByText("Back to list"));
  expect(await screen.findByText("History (2)")).toBeVisible();
});

it("shows a terminal empty page", async () => {
  mount(() => Response.json({ ...page, items: [] }));
  expect(await screen.findByText("No closed decisions match.")).toBeVisible();
  expect(screen.queryByText("Load more")).toBeNull();
});

it("names each history article by its question", async () => {
  const question = "Which delivery date should we use?";
  mount(() => Response.json({ ...page, items: [older, { ...done, question }] }));
  const row = await screen.findByRole("article", { name: question });
  expect(row).toHaveTextContent("Signed off");
});

it("shows closure time in the history header and the earlier answer time with the answer", async () => {
  const recorded = { ...answer, at: "2026-10-30T08:05:00Z" };
  const card = { ...done, closed_at: NOW, answers: [recorded], effective_answer: recorded };
  mount(() => Response.json({ ...page, items: [card] }));
  const row = await screen.findByRole("article");
  expect(row.querySelectorAll("time")).toHaveLength(2);
  expect(row.querySelector("button")?.parentElement?.querySelector("time")).toHaveAttribute("datetime", NOW);
  expect(row.querySelector("p time")).toHaveAttribute("datetime", recorded.at);
});

it("orders known closures before unknown ones and shows refusal and supersession", async () => {
  const replaced = { ...done, id: "replaced", state: "superseded", superseded_by: ["replacement"],
    closed_at: "2026-10-29T00:00:00Z", outcome: { answer: "a", result: "refused", refusal: { text: "Not ready" } } };
  mount(() => Response.json({ ...page, items: [older, replaced, done] }));
  await screen.findByText("Open d-older");
  const rows = screen.getAllByRole("article");
  expect(rows[0]).toHaveTextContent("Outcome: applied");
  expect(rows[0]?.querySelector("time")).toHaveAttribute("datetime", NOW);
  expect(rows[1]?.querySelector("time")).toHaveAttribute("datetime", replaced.closed_at);
  expect(rows[1]).toHaveTextContent("refused Not ready");
  expect(rows[1]).toHaveTextContent("Superseded by: replacement");
  expect(rows[2]).toHaveTextContent("Closing time unknown");
});

it("keeps pages and changed filters across traversal without opening a row", async () => {
  mount(q => Response.json(q.get("q") === "none" ? { ...page, items: [] }
    : q.has("cursor") ? { ...page, items: [older] } : { ...page, next_cursor: "more" }));
  await screen.findByRole("article");
  fireEvent.click(screen.getByText("Back to list"));
  fireEvent.click(await screen.findByText("History (2)"));
  const apply = (value: string) => {
    fireEvent.change(screen.getByLabelText("Search history"), { target: { value } });
    fireEvent.click(screen.getByText("Apply filters"));
  };
  apply("filtered");
  fireEvent.click(await screen.findByText("Load more"));
  await screen.findByText("Open d-older");
  const root = screen.getByTestId("decisions-page");
  root.scrollTop = 125;
  history.back();
  await screen.findByText("History (2)");
  history.forward();
  await screen.findByText("Open d-older");
  expect(root.scrollTop).toBe(125);
  expect(screen.getByLabelText("Search history")).toHaveValue("filtered");
  apply("none");
  await screen.findByText("No closed decisions match.");
  fireEvent.click(screen.getByText("Back to list"));
  await screen.findByText("History (2)");
  history.back();
  await screen.findByText("No closed decisions match.");
  expect(screen.getByLabelText("Search history")).toHaveValue("none");
  expect(location.href + JSON.stringify(history.state)).not.toContain("none");
});

it("keeps keyboard focus through history, context disclosure and return at narrow width", async () => {
  mount(() => Response.json({ ...page, items: [older] }));
  const root = await screen.findByTestId("decisions-page");
  root.style.width = "360px";
  const open = await screen.findByText("Open d-older");
  expect(screen.getByRole("heading", { level: 1 })).toHaveFocus();
  const search = screen.getByLabelText("Search history");
  search.focus();
  fireEvent.keyDown(search, { key: "h" });
  expect(location.pathname).toBe("/decisions/history");
  open.focus();
  fireEvent.click(open, { detail: 0 });
  const more = await screen.findByText("Read more context");
  expect(screen.getByRole("heading", { name: "Start of question from asker: An older request? End of question from asker." })).toHaveFocus();
  more.focus();
  fireEvent.click(more, { detail: 0 });
  expect(more).toHaveFocus();
  expect(screen.getByText("More background.")).toBeVisible();
  fireEvent.click(screen.getByText("Back to list"), { detail: 0 });
  expect(await screen.findByText("Open d-older")).toHaveFocus();
  fireEvent.keyDown(screen.getByText("Open d-older"), { key: "h" });
  expect(await screen.findByText("History (2)")).toHaveFocus();
});

it("recovers from a reversed date range with fresh history results", async () => {
  mount(q => Response.json(q.has("since") ? { ...page, items: [{ ...older, closed_at: "2026-10-31T10:00:00Z" }] } : page));
  await screen.findByRole("article");
  fireEvent.change(screen.getByLabelText("From"), { target: { value: "2026-10-31" } });
  fireEvent.change(screen.getByLabelText("To"), { target: { value: "2026-10-30" } });
  fireEvent.click(screen.getByText("Apply filters"));
  expect(screen.getByRole("alert")).toHaveTextContent("From must be on or before To.");
  fireEvent.change(screen.getByLabelText("To"), { target: { value: "2026-11-01" } });
  fireEvent.click(screen.getByText("Apply filters"));
  expect(await screen.findByText("Open d-older")).toBeVisible();
  expect(screen.queryByRole("alert")).toBeNull();
});
it("shows viewer notices once per history card, not per answer", async () => {
  const card = { ...older, answers: [answer, { ...answer, id: "b" }],
    view_flags: ["answered_as_you_elsewhere", "answer_after_withdraw"] };
  mount(() => Response.json({ ...page, items: [card] }));
  await screen.findByRole("article");
  expect(screen.getByText("answered under your id; local origin not confirmed")).toBeVisible();
  expect(screen.getByText("your answer arrived after the withdraw")).toBeVisible();
});

it("hides stale viewer notices in history without a viewer", async () => {
  const card = { ...older, view_flags: ["answered_as_you_elsewhere", "answer_after_withdraw"] };
  mount(() => Response.json({ ...page, viewer: undefined, items: [card] }));
  const row = await screen.findByRole("article");
  expect(row).not.toHaveTextContent("answered under your id; local origin not confirmed");
  expect(row).not.toHaveTextContent("your answer arrived after the withdraw");
});

const kept = "Kept, did not decide";
for (const surface of ["detail", "history"]) {
  async function showAnswers(card: DecisionCard) {
    if (surface === "detail") {
      render(<Timeline card={{ ...card, timeline: card.answers.map(a => ({
        event_id: a.id, kind: "answer", author: a.decider.id, at: NOW,
      })) }} />);
      return screen.getByRole("region", { name: "Timeline" });
    }
    mount(() => Response.json({ ...page, items: [card] }));
    return screen.findByRole("article");
  }

  it.each([{}, { status: "" }])("labels a retained answer on withdrawal in " + surface + " (%j)", async fields => {
    const row = await showAnswers({ ...older, answers: [{ ...answer, ...fields } as DecisionAnswer] });
    expect(row).toHaveTextContent(kept);
    expect(row).not.toHaveTextContent(/refused/i);
  });

  it(surface + " never calls the deciding answer kept when its record has no status", async () => {
    const row = await showAnswers({ ...done, answers: [{ ...answer }], effective_answer: { ...answer } });
    expect(row).toHaveTextContent("Signed off");
    expect(row).not.toHaveTextContent(kept);
  });

  it(surface + " distinguishes the pinned answer from an identical retained sibling", async () => {
    // The effective copy on the wire omits status. The answers array retains it.
    const row = await showAnswers({ ...done, answers: [
      { ...answer, status: "pinned" }, { ...answer, id: "sibling" },
    ] });
    const lines = row.querySelectorAll(surface === "detail" ? "ol > li" : "div.space-y-1 > p");
    expect(lines).toHaveLength(2);
    expect(lines[0]).toHaveTextContent("pinned");
    expect(lines[0]).not.toHaveTextContent(kept);
    expect(lines[1]).toHaveTextContent(kept);
  });

  it(surface + " preserves known and future statuses without assigning a new label", async () => {
    const statuses = ["pinned", "agreeing", "conflicting", "refused", "future"];
    const answers = statuses.map(status => ({ ...answer, id: status, status } as DecisionAnswer));
    const row = await showAnswers({ ...older, answers });
    for (const status of statuses) expect(row).toHaveTextContent(status);
    expect(row).not.toHaveTextContent(kept);
  });

  it(surface + " leaves missing status unexplained when events are unsupported", async () => {
    const row = await showAnswers({ ...older, flags: ["unsupported_events"], answers: [answer] });
    expect(row).toHaveTextContent("Signed off");
    expect(row).not.toHaveTextContent(kept);
  });
}

it("does not label an effective answer missing from the history answers array", async () => {
  mount(() => Response.json({ ...page, items: [{ ...done, answers: [] }] }));
  const row = await screen.findByRole("article");
  expect(row).toHaveTextContent("Signed off");
  expect(row).not.toHaveTextContent(kept);
  expect(row).not.toHaveTextContent(/pinned|refused/i);
});

it("requests a withdrawn detail from board history with a cached list and no intersection observer", async () => {
  const question = "Archive the sample report?";
  const card = makeCard({ question, state: "withdrawn", context: "", recommend: null,
    withdrawn: { reason_code: "no_longer_needed" }, options: [{ id: "yes", label: "Yes" }, { id: "no", label: "No" }] });
  const list = envelope([card], { viewer: undefined });
  const detailPath = "/api/v1/decisions/" + card.id;
  const reads: string[] = [];
  history.replaceState(null, "", "/decisions");
  vi.stubGlobal("IntersectionObserver", undefined);
  vi.stubGlobal("WebSocket", undefined);
  vi.stubGlobal("fetch", async (url: string) => {
    const { pathname, searchParams } = new URL(url, location.origin);
    reads.push(pathname);
    if (pathname === detailPath) return Response.json(card);
    if (searchParams.get("view") === "history") return Response.json({
      ...list, view: "history", items: [{ ...card, closed_at: NOW }], awaiting_outcome: 0, unknown_time_left_out: 0,
    });
    return Response.json(list);
  });
  render(<NavigationProvider><DecisionsPage /></NavigationProvider>);
  fireEvent.click(await screen.findByRole("button", { name: "History (1)" }));
  const row = await screen.findByRole("article", { name: question });
  expect(reads).not.toContain(detailPath);
  fireEvent.click(await screen.findByRole("button", { name: "Open " + card.short_id }));
  expect(row.isConnected).toBe(false);
  await waitFor(() => expect(reads.filter(path => path === detailPath)).toHaveLength(1));
  expect(await screen.findByRole("heading", {
    level: 2, name: "Start of question from asker: " + question + " End of question from asker.",
  })).toBeVisible();
  expect(screen.getByRole("region", { name: "Timeline" })).toHaveTextContent("no_longer_needed");
});
