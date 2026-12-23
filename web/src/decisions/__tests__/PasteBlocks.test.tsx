import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { AnswerDetails } from "../CardDetail";
import { DecisionsView } from "../DecisionsView";
import { envelope, makeCard, stubServer } from "./testkit";

const command = "  echo  a_b_c * <tag> &\n\n  second  ";
const quote = "  One   two\n\nNext line  ";
const text = ["Intro with `inline`.", "", "```sh", command, "", "```", "", ">   One   two", ">", "> Next line  "].join("\n");

async function openCard(context = text) {
  const card = makeCard({ context });
  const server = stubServer(({ url }) => [200, url.endsWith(card.id) ? card : envelope([card])]);
  render(<DecisionsView client={server.client} transport="poll" mode="card" decisionId={card.id} />);
  const region = await screen.findByRole("region", { name: "Context" });
  const expand = within(region).queryByRole("button", { name: "Read more context" });
  if (expand) fireEvent.click(expand);
  return within(region);
}

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  vi.unstubAllGlobals();
});

it("copies two literal blocks independently with native keyboard buttons and no trailing newline", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const region = await openCard();
  const buttons = region.getAllByRole("button", { name: "Copy" });
  expect(buttons).toHaveLength(2);
  for (const [index, button] of buttons.entries()) {
    expect(button).toHaveAttribute("type", "button");
    expect(button.tabIndex).toBe(0);
    button.focus();
    expect(button).toHaveFocus();
    // Unlike a browser, jsdom needs the default activation dispatched explicitly.
    const key = index === 0 ? "Enter" : " ";
    expect(fireEvent.keyDown(button, { key })).toBe(true);
    if (key === "Enter") fireEvent.click(button, { detail: 0 });
    expect(fireEvent.keyUp(button, { key })).toBe(true);
    if (key === " ") fireEvent.click(button, { detail: 0 });
    await waitFor(() => expect(region.getAllByText("Copied")).toHaveLength(index + 1));
  }
  expect(writeText.mock.calls).toEqual([[command], [quote]]);
  expect(region.getAllByRole("status").filter(el => el.textContent === "Copied")).toHaveLength(2);
});

it("preserves final tabs and spaces in a quote without a summary or trailing blank lines in the copy", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const region = await openCard("\r\n> text\t  \r\n  \r\n");
  fireEvent.click(region.getByRole("button", { name: "Copy" }));
  await region.findByText("Copied");
  expect(writeText.mock.calls).toEqual([["text\t  "]]);
});

it("selects only the refused block for manual copying", async () => {
  vi.stubGlobal("navigator", { clipboard: { writeText: vi.fn().mockRejectedValue(new Error("denied")) } });
  const region = await openCard();
  const second = region.getAllByRole("button", { name: "Copy" })[1];
  if (!second) throw new Error("Missing second copy button");
  fireEvent.click(second);
  expect(await region.findByText(/Clipboard unavailable/)).toHaveAttribute("role", "status");
  expect(window.getSelection()?.toString()).toBe(quote);
  expect(region.queryByText("Copied")).toBeNull();
});

it("leaves prose and inline code alone and treats a quoted command literally", async () => {
  const region = await openCard("Use `inline`.\n\n> [not a link](https://example.org) **literal**");
  expect(region.getAllByRole("button", { name: "Copy" })).toHaveLength(1);
  expect(region.getByText("[not a link](https://example.org) **literal**")).toBeVisible();
  expect(region.queryByRole("link")).toBeNull();
});

it("keeps blank lines inside a fence directly after the summary", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const region = await openCard("Summary\n~~~\nfirst\n\nsecond\n~~~");
  fireEvent.click(region.getByRole("button", { name: "Copy" }));
  expect(writeText).toHaveBeenCalledWith("first\n\nsecond");
  await region.findByText("Copied");
});

it("copies only the fence in an own answer and leaves the rest literal", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const before = "> **Wait** [review](https://example.org)";
  const after = "<b>Not an option</b>";
  const note = [before, "```sh", command, "", "```", after].join("\n");
  const { container } = render(<AnswerDetails answer={{
    id: "own", answer_form: "own", option: null, input_value: null, note,
    decider: makeCard().asker, channel: "web",
  }} />);
  expect(container.querySelector("blockquote")).toHaveTextContent(before);
  expect(container.querySelector("blockquote")).toHaveTextContent(after);
  expect(container.querySelector("a, b, blockquote strong, tag")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Copy" }));
  await screen.findByText("Copied");
  expect(writeText.mock.calls).toEqual([[command]]);
});

const warning = "~~~DO NOT RUN [review](https://example.org) <b>wait</b>";
const fenced = [warning, command, "", "~~~"].join("\n");

it.each(["own", "option", "free_text"] as const)("keeps the warning outside copied %s text", async form => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const { container } = render(<AnswerDetails answer={{
    id: "answer", answer_form: form, option: form === "option" ? "approve" : null, input_value: null,
    note: fenced, decider: makeCard().asker, channel: "web",
  }} />);
  const block = container.querySelector("pre");
  expect(block).toBeVisible();
  expect(block?.textContent).toBe(fenced);
  expect(container.querySelector("a, b, tag")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Copy" }));
  await screen.findByText("Copied");
  expect(writeText.mock.calls).toEqual([[command]]);
});

it("keeps the context fence warning visible without copying or formatting it", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  const region = await openCard(fenced);
  expect(region.getByText(warning)).toBeVisible();
  expect(region.queryByRole("link")).toBeNull();
  fireEvent.click(region.getByRole("button", { name: "Copy" }));
  await region.findByText("Copied");
  expect(writeText.mock.calls).toEqual([[command]]);
});
