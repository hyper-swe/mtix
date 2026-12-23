import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { expect, it } from "vitest";
import { DecisionsView } from "../DecisionsView";
import { DECISIONS_CSS } from "../styles";
import { envelope, makeCard, stubServer } from "./testkit";

async function detail(card = makeCard(), status = 201, code = "") {
  const server = stubServer(({ method, url }) => method === "POST"
    ? [status, { error: { code, message: "Write unavailable", fix: "Ask the board owner" } }]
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
    expect(r).toHaveAccessibleName("Choice " + i);
    expect(r.closest("label")).toHaveTextContent((i + 1) + ". Choice " + i);
  });
});

it("retains the last paragraph and wraps unbroken content inside the card", async () => {
  const word = "a".repeat(1600);
  await detail(makeCard({ source: { run: word }, options: [{ id: "x", label: word }], context: word + "\n\nEnd of context" }));
  const context = screen.getByRole("region", { name: "Context" });
  expect(context).toHaveTextContent(word);
  expect(context).toHaveTextContent("End of context");
  // DOM tests can check the applied wrapping rule, not pixel geometry.
  const style = document.createElement("style");
  style.textContent = DECISIONS_CSS;
  document.head.append(style);
  try {
    expect(getComputedStyle(screen.getByRole("article")).overflowWrap).toBe("anywhere");
    for (const field of [screen.getByText("run=" + word), screen.getByRole("radio").closest("label")]) {
      expect(getComputedStyle(field as HTMLElement).maxWidth).toBe("100%");
    }
  } finally { style.remove(); }
});

it("moves from keyboard activation to confirmation and posts only after confirmation", async () => {
  const s = await detail();
  const option = screen.getByRole("radio", { name: "approve" });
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
    fireEvent.click(screen.getByRole("radio", { name: "approve" }));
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
  expect(row).toHaveTextContent(/OPEN.*12:00.*hyperswe.*1 option.*Start today/);
  expect(screen.queryByText(/Needs attention|last synced/i)).toBeNull();
  fireEvent.click(within(row).getByRole("button", { name: /Open/ }));
  expect(await screen.findByRole("region", { name: "Context" })).toHaveTextContent("Round 3 green");
});

it("labels notes and input values under their own timeline answers", async () => {
  const answers = [
    { id: "one", option: null, input_value: null, note: "Next week", decider: makeCard().asker, channel: "web" },
    { id: "two", option: "go", input_value: "\u001b[31m東京\nJune", note: "", decider: makeCard().asker, channel: "web" },
  ];
  await detail(makeCard({ state: "superseded", answers,
    timeline: answers.map(a => ({ event_id: a.id, kind: "answer", author: a.decider.id })) }));
  const timeline = within(screen.getByRole("region", { name: "Timeline" }));
  const rows = timeline.getAllByRole("listitem");
  expect(rows[0]).toHaveTextContent(/Note:\s*Next week/);
  expect(rows[0]).not.toHaveTextContent("Input value:");
  expect(rows[1]).toHaveTextContent(/Input value:\s*東京 June/);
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
      expect(fields[0]).toHaveTextContent("Input value: " + id + "שלום");
      expect(fields[1]).toHaveTextContent("مرحبا " + id);
      expect(row.querySelectorAll(".mtix-d-answer-detail > strong:first-child")).toHaveLength(0);
    });
  }
  expect(DECISIONS_CSS).toMatch(/\.mtix-d-answer-detail\s*\{[^}]*border:/);
  expect(answers[0]?.note).toContain("\u202e");
});
