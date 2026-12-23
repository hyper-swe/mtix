import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { expect, it } from "vitest";
import { DecisionsView } from "../DecisionsView";
import { DECISIONS_CSS } from "../styles";
import { visibleCopy, envelope, makeCard, stubServer } from "./testkit";

async function detail(card = makeCard(), status = 201, code = "", message = "Write unavailable") {
  const server = stubServer(({ method, url }) => method === "POST"
    ? [status, { error: { code, message, fix: "Ask the board owner" },
      ...(status === 500 ? { saved: true, id: card.id, event_id: "event" } : {}) }]
    : [200, url.split("?")[0]?.endsWith("/decisions") ? envelope([card]) : card]);
  render(<DecisionsView client={server.client} transport="poll" mode="card" decisionId={card.id} />);
  await screen.findByRole("article");
  return server;
}

it("separates facts and sections in reading order before the timeline", async () => {
  await detail(makeCard({ links: [{ kind: "doc", url: "https://example.org", required: true }] }));
  const card = screen.getByRole("article");
  expect(Array.from(card.querySelectorAll("dt"), e => e.textContent).slice(0, 6))
    .toEqual(["Status", "Asked by", "Asked", "Answer by", "Ticket", "Deadline"]);
  const sections = ["Question", "Context", "Options (3)", "Links", "Recommendation", "Answer", "Timeline"];
  expect(within(card).getAllByRole("heading").map(e => e.textContent).filter(t => sections.includes(t ?? "")))
    .toEqual(sections);
  expect(screen.getByRole("region", { name: "Links" })).toHaveTextContent(/required/i);
});

it.each([0, 1, 10])("gives %i choices distinct numbered labels and one native group", async count => {
  const options = Array.from({ length: count }, (_, i) => ({ id: String(i), label: "Choice " + i }));
  await detail(makeCard({ options, recommend: null }));
  const group = screen.getByRole("group", { name: "Options (" + count + ")" });
  expect(group.tagName).toBe("FIELDSET");
  const radios = within(group).queryAllByRole("radio");
  expect(radios).toHaveLength(count);
  if (!count) {
    expect(screen.getByRole("textbox", { name: /Note.*required/ })).toBeInTheDocument();
    return;
  }
  expect(new Set(radios.map(r => r.getAttribute("name"))).size).toBe(1);
  radios.forEach((r, i) => {
    expect(r).not.toBeChecked();
    expect(r).toHaveAccessibleName(`Start of option ${i + 1} from asker: Choice ${i} End of option ${i + 1} from asker.`);
    expect(visibleCopy(r.closest("label"))).toContain((i + 1) + ". Choice " + i);
  });
});

it("retains the last paragraph and wraps unbroken content inside the card", async () => {
  const word = "a".repeat(1600);
  await detail(makeCard({ source: { run: word }, options: [{ id: "x", label: word }], context: word + "\n\nEnd of context" }));
  const context = screen.getByRole("region", { name: "Context" });
  fireEvent.click(within(context).getByRole("button", { name: "Read more context" }));
  expect(context).toHaveTextContent(word);
  expect(context).toHaveTextContent("End of context");
  // DOM tests can check the applied wrapping rule, not pixel geometry.
  const style = document.createElement("style");
  style.textContent = DECISIONS_CSS;
  document.head.append(style);
  try {
    expect(getComputedStyle(screen.getByRole("article")).overflowWrap).toBe("anywhere");
    for (const field of [screen.getByText("run").closest("dd"), screen.getByRole("radio").closest("label")]) {
      expect(getComputedStyle(field as HTMLElement).maxWidth).toBe("100%");
    }
  } finally { style.remove(); }
});

it("moves from keyboard activation to confirmation and posts only after confirmation", async () => {
  const s = await detail();
  const option = screen.getByRole("radio", { name: /from asker: approve End of option/ });
  expect(option.tabIndex).toBe(0);
  expect(option).toBeEnabled();
  // jsdom has no native Tab traversal or Space/Enter activation.
  fireEvent.keyDown(document.activeElement as Element, { key: "Tab" });
  option.focus();
  fireEvent.keyDown(option, { key: " " });
  fireEvent.keyUp(option, { key: " " });
  option.click();
  const send = screen.getByRole("button", { name: "Send answer" });
  send.focus();
  fireEvent.keyDown(send, { key: "Enter", ctrlKey: true });
  const confirm = screen.getByRole("button", { name: "Confirm" });
  expect(confirm).toHaveFocus();
  fireEvent.keyUp(confirm, { key: "Enter", ctrlKey: true });
  expect(s.calls.some(c => c.method === "POST")).toBe(false);
  expect(confirm.tabIndex).toBe(0);
  fireEvent.keyDown(confirm, { key: "Enter" });
  fireEvent.click(confirm);
  await waitFor(() => expect(s.calls.filter(c => c.method === "POST")).toHaveLength(1));
});

it.each([[503, "DECISIONS_UNAVAILABLE"], [401, "SESSION_REQUIRED"]] as const)(
  "keeps the decision readable after %i %s", async (status, code) => {
    await detail(makeCard(), status, code);
    fireEvent.click(screen.getByRole("radio", { name: /from asker: approve End of option/ }));
    fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
    const alert = await screen.findByRole("alert");
    for (const text of [code, "Write unavailable", "Ask the board owner", "cannot answer here"]) {
      expect(alert).toHaveTextContent(text);
    }
    expect(screen.getByRole("region", { name: "Context" })).toHaveTextContent("Round 3 green");
    expect(screen.getByRole("button", { name: "Send answer" })).toHaveAttribute("aria-disabled", "true");
  });

it("leads with the question and shows the deadline without viewer metadata", async () => {
  const card = makeCard({ recommend: { option: "a" }, options: [{ id: "a", label: "Start today" }] });
  Reflect.deleteProperty(card, "view_flags");
  const s = stubServer(({ url }) => [200, url.split("?")[0]?.endsWith("/decisions") ? envelope([card], { viewer: undefined }) : card]);
  render(<DecisionsView client={s.client} transport="poll" />);
  const row = await screen.findByRole("article");
  expect(row.firstElementChild).toHaveTextContent("Merge the run");
  expect(row).toHaveTextContent(/OPEN.*Due.*hyperswe.*1 option.*Start today/);
  const deadline = card.deadline ?? "";
  const time = within(row).getByTitle(deadline);
  expect(time).toHaveAttribute("datetime", deadline);
  expect(time).toHaveTextContent(new Date(deadline).toLocaleString());
  expect(screen.queryByText(/Needs attention|last synced/i)).toBeNull();
  fireEvent.click(within(row).getByRole("button", { name: /Open/ }));
  expect(await screen.findByRole("region", { name: "Context" })).toHaveTextContent("Round 3 green");
});

it("shows an own answer as distinct from a listed choice named in the note", async () => {
  const answer = { id: "one", answer_form: "own" as const, option: null, input_value: null,
    note: "Do not approve", decider: makeCard().asker, channel: "web" };
  await detail(makeCard({ state: "applied", answers: [answer],
    timeline: [{ event_id: answer.id, kind: "answer", author: answer.decider.id }] }));
  const row = within(screen.getByRole("region", { name: "Timeline" })).getByRole("listitem");
  expect(row).toHaveTextContent("Own answer, none of the listed options");
  expect(row).toHaveTextContent("Do not approve");
  expect(row).not.toHaveTextContent("approve by");
});

it("quotes own words literally in conflicts and the timeline, without guessing a missing form", async () => {
  const words = "**No** [approve](https://example.org) <b>wait</b>";
  const base = { decider: makeCard().asker, channel: "web", input_value: null, status: "conflicting" as const };
  const answers = [
    { ...base, id: "own", option: null, answer_form: "own" as const, note: words },
    { ...base, id: "missing", option: "approve", note: words },
    { ...base, id: "invalid", option: null, answer_form: "option" as const, note: "" },
    { ...base, id: "picked", option: "decline", answer_form: "option" as const, note: "Not yet" },
  ];
  await detail(makeCard({ state: "conflicted", answers,
    timeline: answers.map(a => ({ event_id: a.id, kind: "answer", author: a.decider.id })) }));
  for (const name of ["Conflicting answers", "Timeline"]) {
    const rows = within(screen.getByRole("region", { name })).getAllByRole("listitem");
    expect(rows[0]).toHaveTextContent("Own answer, none of the listed options");
    expect(rows[0]?.querySelector("blockquote")).toHaveTextContent(words);
    expect(rows[0]?.querySelector("a, b, blockquote strong")).toBeNull();
    expect(rows[1]).toHaveTextContent("Unknown answer form");
    expect(rows[1]).not.toHaveTextContent("approve by");
    expect(rows[2]).toHaveTextContent("Unknown answer form");
    expect(visibleCopy(rows[3])).toContain("decline by");
  }
});

it("labels notes and input values under their own timeline answers", async () => {
  const answers = [
    { id: "one", answer_form: "free_text" as const, option: null, input_value: null, note: "Next week", decider: makeCard().asker, channel: "web" },
    { id: "two", option: "go", input_value: "\u001b[31m東京\nJune", note: "", decider: makeCard().asker, channel: "web" },
  ];
  await detail(makeCard({ state: "superseded", answers,
    timeline: answers.map(a => ({ event_id: a.id, kind: "answer", author: a.decider.id })) }));
  const timeline = within(screen.getByRole("region", { name: "Timeline" }));
  const rows = timeline.getAllByRole("listitem");
  expect(visibleCopy(rows[0])).toMatch(/Note:\s*Next week/);
  expect(rows[0]).toHaveTextContent("Free text by");
  expect(rows[0]).not.toHaveTextContent("Input value:");
  expect(visibleCopy(rows[1])).toMatch(/Input value:\s*東京 June/);
  expect(rows[1]).not.toHaveTextContent("Note:");
});

it("keeps misleading answer labels inside quoted content in conflicts and history", async () => {
  const answers = ["reviewer", "owner"].map(id => ({
    id, option: null, channel: "web", decider: { id, kind: "user" }, status: "conflicting" as const,
    note: "# Input value: " + id + "\u202eשלום\n\n**Note:**", input_value: "Note:\n\u2067مرحبا\u2069 " + id,
  }));
  await detail(makeCard({ state: "conflicted", answers,
    timeline: answers.map(a => ({ event_id: a.id, kind: "answer", author: a.id })) }));
  for (const name of ["Conflicting answers", "Timeline"]) {
    const region = screen.getByRole("region", { name });
    expect(region.textContent).not.toMatch(/[\u202e\u2067\u2069]/);
    const rows = within(region).getAllByRole("listitem");
    answers.forEach(({ id }, index) => {
      const row = rows[index];
      if (!row) throw new Error("Missing answer row");
      const fields = row.querySelectorAll(".mtix-d-answer-detail");
      expect(fields).toHaveLength(2);
      fields.forEach(field => expect(field).toHaveClass("border", "[unicode-bidi:isolate]"));
      expect(fields[1]).toHaveClass("whitespace-pre-wrap");
      expect(fields[1]?.textContent).toContain("Note:\n");
      expect(fields[0]).toHaveTextContent("Input value: " + id + "שלום");
      expect(fields[1]).toHaveTextContent("مرحبا " + id);
      expect(row.querySelectorAll(".mtix-d-answer-detail > strong:first-child")).toHaveLength(0);
    });
  }
  expect(DECISIONS_CSS).toMatch(/\.mtix-d-answer-detail\s*\{[^}]*border:/);
  expect(answers[0]?.note).toContain("\u202e");
});

it("keeps the saved own-answer event visible without offering another send", async () => {
  const server = await detail(makeCard(), 500, "INTERNAL_ERROR", "Answer saved, but the updated card is unavailable.");
  const words = "**No** [wait](https://example.org)";
  fireEvent.change(screen.getByRole("textbox"), { target: { value: "approve" } });
  fireEvent.click(screen.getByText("Send answer"));
  expect(screen.queryByText("Confirm")).toBeNull();
  expect(server.calls.some(c => c.method === "POST")).toBe(false);
  fireEvent.click(screen.getByRole("button", { name: "My own answer" }));
  const editor = screen.getByRole("textbox");
  expect(editor).toHaveFocus();
  fireEvent.change(editor, { target: { value: words } });
  fireEvent.keyDown(editor, { key: "Enter", ctrlKey: true });
  const review = screen.getByRole("group", { name: "Confirm answer" });
  expect(review.querySelector("blockquote")).toHaveTextContent(words);
  expect(review.querySelector("a, strong")).toBeNull();
  fireEvent.click(within(review).getByText("Confirm"));
  expect(await screen.findByText(/Answer saved/)).toHaveTextContent("Event: event");
  expect(screen.queryByText("Send again")).toBeNull();
  const posts = server.calls.filter(call => call.method === "POST");
  expect(posts).toHaveLength(1);
  expect(posts[0]?.body).toEqual({ own_answer: true, note: words, opened_links: [], request_key: expect.any(String) });
});

it("displays a saved answer notice without calling it unconfirmed", async () => {
  const message = "Answer saved, but the updated card is unavailable.";
  await detail(makeCard(), 500, "INTERNAL_ERROR", message);
  fireEvent.click(screen.getByRole("radio", { name: /from asker: approve End of option/ }));
  fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
  fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
  expect(await screen.findByText(/Answer saved/)).toHaveTextContent(/Refresh/);
  expect(screen.queryByText(/Answer not confirmed/)).toBeNull();
});

it("keeps the summary while expanding safe context in place", async () => {
  await detail(makeCard({ context: "Short reason.\n\n" + "Detail ".repeat(100) + "![Evidence](https://example.org/card.png)" }));
  const region = screen.getByRole("region", { name: "Context" });
  const button = within(region).getByRole("button", { name: "Read more context" });
  expect(button.tagName).toBe("BUTTON");
  expect(button).toHaveAttribute("aria-expanded", "false");
  const short = within(region).getByText("Short reason.");
  expect(short).toBeVisible();
  expect(region.querySelector("a")).toBeNull();
  button.focus();
  fireEvent.click(button);
  expect(button).toHaveFocus();
  expect(button).toHaveAttribute("aria-expanded", "true");
  const target = document.getElementById(button.getAttribute("aria-controls") ?? "");
  expect(target).toBeVisible();
  expect(short).toBeVisible();
  expect(region.querySelector("img")).toBeNull();
  expect(within(region).getByRole("link")).toHaveAttribute("href", "https://example.org/card.png");
  fireEvent.click(button);
  expect(button).toHaveAttribute("aria-expanded", "false");
  expect(target).not.toBeVisible();
});

it.each(["", "  ", "Brief"])("needs no disclosure for short or absent context: %s", async context => {
  await detail(makeCard({ context }));
  const region = screen.getByRole("region", { name: "Context" });
  expect(region).toHaveTextContent(context.trim() ? "The asker gave no further background." : "The asker gave no background.");
  expect(within(region).queryByRole("button")).toBeNull();
});

it.each(["Enter", " "])("allows native activation with %s on closed cards", async key => {
  const card = makeCard({ state: "withdrawn", context: "Brief.\n\nRemaining text. <script>bad()</script> [bad](javascript:bad)" });
  await detail(card);
  const button = screen.getByRole("button", { name: "Read more context" });
  expect(screen.queryByText(/Remaining text/)).toBeNull();
  button.focus();
  // The DOM emulator does not dispatch the native button click for keyboard events.
  expect(fireEvent.keyDown(button, { key })).toBe(true);
  expect(fireEvent.keyUp(button, { key })).toBe(true);
  fireEvent.click(button, { detail: 0 });
  expect(button).toHaveFocus();
  expect(button).toHaveAccessibleName("Show less context");
  const region = screen.getByRole("region", { name: "Context" });
  expect(region).toHaveTextContent("Remaining text.");
  expect(region.querySelector("script, a[href^='javascript:']")).toBeNull();
  fireEvent.click(screen.getByText("Refresh"));
  expect(await screen.findByText("Show less context")).toBeVisible();
  button.focus();
  expect(fireEvent.keyDown(button, { key })).toBe(true);
  expect(fireEvent.keyUp(button, { key })).toBe(true);
  fireEvent.click(button, { detail: 0 });
  expect(button).toHaveFocus();
  expect(button).toHaveAttribute("aria-expanded", "false");
  expect(screen.queryByText(/Remaining text/)).toBeNull();
});

it("keeps list markers, paragraph spacing and compact pipe tables in the background", async () => {
  const context = ["Summary.", "", "First paragraph.", "", "Second paragraph.", "",
    "- Alpha", "+ Beta", "", "1. One", "2. Two", "", "Name | Risk", ":- | -:", "Choice | none"].join("\n");
  await detail(makeCard({ context }));
  const region = screen.getByRole("region", { name: "Context" });
  fireEvent.click(within(region).getByRole("button", { name: "Read more context" }));
  const prose = within(region).getByText("First paragraph.").parentElement;
  expect(prose).toHaveClass("space-y-2", "[&_ul]:list-disc", "[&_ol]:list-decimal");
  expect(region.querySelectorAll("ul > li")).toHaveLength(2);
  expect(region.querySelectorAll("ol > li")).toHaveLength(2);
  expect(within(region).getByRole("columnheader", { name: "Risk" })).toBeVisible();
  expect(within(region).getByRole("cell", { name: "none" })).toBeVisible();
});
