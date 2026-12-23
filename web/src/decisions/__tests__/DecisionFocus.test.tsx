import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { DecisionsView } from "../DecisionsView";
import { envelope, makeCard, stubServer } from "./testkit";

const a = makeCard({ id: "a", short_id: "d-a", question: "First?" });
const b = makeCard({ id: "b", short_id: "d-b", question: "Second?" });
const button = (name: string) => screen.getByRole("button", { name });
const radio = (name: string) => screen.getByRole("radio", { name: new RegExp("from asker: " + name + " End of option") });

it.each([["Enter", false], ["Enter", true], [" ", false]] as const)(
  "requires a release before confirming with %s (control %s)", async (key, ctrlKey) => {
    const s = stubServer(c => c.method === "POST" ? [201, {}] : [200, c.url.endsWith("/a") ? a : envelope([a])]);
    render(<DecisionsView client={s.client} mode="card" decisionId="a" />);
    await screen.findByRole("form");
    fireEvent.click(radio("approve"));
    const send = button("Send answer");
    send.focus();
    if (fireEvent.keyDown(send, { key, ctrlKey })) fireEvent.click(send, { detail: 0 });
    const confirm = button("Confirm");
    expect(confirm).toHaveFocus();
    const posts = () => s.calls.filter(c => c.method === "POST");
    if (fireEvent.keyDown(confirm, { key, ctrlKey, repeat: true })) fireEvent.click(confirm, { detail: 0 });
    expect(posts()).toHaveLength(0);
    expect(fireEvent.keyDown(confirm, { key, ctrlKey, repeat: true })).toBe(false);
    fireEvent.keyUp(confirm, { key, ctrlKey });
    expect(posts()).toHaveLength(0);
    expect(fireEvent.keyDown(confirm, { key, repeat: true })).toBe(false);
    if (fireEvent.keyDown(confirm, { key })) fireEvent.click(confirm, { detail: 0 });
    fireEvent.keyUp(confirm, { key });
    await waitFor(() => expect(posts()).toHaveLength(1));
  });

it("respects focus that moved while the chosen card loaded", async () => {
  const s = stubServer(() => [200, envelope([a])]);
  let finish = () => {};
  s.client.show = () => new Promise(resolve => { finish = () => resolve(a); });
  render(<><input aria-label="Outside" /><DecisionsView client={s.client} /></>);
  fireEvent.click(await screen.findByText("Open d-a"));
  await screen.findByText("Loading decision");
  const editor = screen.getByLabelText("Outside");
  editor.focus();
  await act(async () => { finish(); });
  await screen.findByRole("form");
  expect(editor).toHaveFocus();
});

it("keeps named sections open across Back and restores the secondary row", async () => {
  const cards = ["needs_attention", "closed_without_your_answer", "set_aside"].map((flag, i) =>
    makeCard({ id: String(i), short_id: "d-" + i, view_flags: [flag] }));
  const done = makeCard({ id: "done", short_id: "d-done", state: "applied",
    effective_answer: { id: "e", option: null, input_value: null, note: "", channel: "web", decider: a.asker } });
  const s = stubServer(c => [200, cards.find(item => c.url.endsWith("/" + item.id)) ?? envelope([...cards, done])]);
  render(<DecisionsView client={s.client} />);
  await screen.findByRole("list");
  for (const title of ["Needs attention", "Closed without your answer", "Set aside", "Decided for you"]) {
    fireEvent.click(button("Show " + title));
    expect(button("Hide " + title)).toHaveAttribute("aria-expanded", "true");
  }
  fireEvent.click(button("Open d-0"));
  await screen.findByRole("form");
  expect(button("Acknowledge attention")).toBeEnabled();
  fireEvent.click(button("Back to list"));
  expect(screen.getByTestId("card-d-0")).toHaveFocus();
  fireEvent.click(button("Open d-1"));
  await screen.findByRole("form");
  expect(button("Acknowledge")).toBeEnabled();
});

it("recovers focus from a disappearing row and collapsed history", async () => {
  let items = [a, b, makeCard({ id: "old", short_id: "d-old", state: "applied" })];
  const s = stubServer(() => [200, envelope(items)]);
  vi.useFakeTimers();
  try {
    render(<DecisionsView client={s.client} pollInterval={2} />);
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    act(() => screen.getByTestId("card-d-a").focus());
    items = items.slice(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(2100); });
    expect(screen.getByTestId("card-d-b")).toHaveFocus();
    fireEvent.click(button("History (1)"));
    const old = screen.getByTestId("card-d-old");
    act(() => old.focus());
    fireEvent.keyDown(old, { key: "h" });
    expect(button("History (1)")).toHaveFocus();
    items = [...items, a];
    await act(async () => { await vi.advanceTimersByTimeAsync(2100); });
    expect(button("1 new, show")).toBeEnabled();
  } finally { vi.useRealTimers(); }
});

it("returns Cancel to Send and every correction button to its named field", async () => {
  const s = stubServer(c => c.method === "POST" ? [422, { error: { code: "INVALID_OPTION", message: "Check" } }] :
    [200, c.url.endsWith("/a") ? a : envelope([a])]);
  render(<DecisionsView client={s.client} mode="card" decisionId="a" />);
  await screen.findByRole("form");
  fireEvent.click(radio("directive"));
  const input = screen.getByLabelText("Input");
  fireEvent.change(input, { target: { value: "wait" } });
  fireEvent.click(button("Send answer"));
  fireEvent.click(button("Cancel"));
  expect(button("Send answer")).toHaveFocus();
  fireEvent.click(button("Send answer"));
  fireEvent.click(button("Confirm"));
  await screen.findByRole("alert");
  fireEvent.click(button("Go to options"));
  expect(radio("directive")).toHaveFocus();
  fireEvent.click(button("Go to input"));
  expect(input).toHaveFocus();
  fireEvent.click(button("Go to note"));
  expect(screen.getByLabelText("Note (optional)")).toHaveFocus();
});

it.each(["pointer", "fresh press"])("allows a %s after a lost release without accepting repeats", async method => {
  const s = stubServer(c => c.method === "POST" ? [201, {}] : [200, c.url.endsWith("/a") ? a : envelope([a])]);
  render(<DecisionsView client={s.client} mode="card" decisionId="a" />);
  await screen.findByRole("form");
  fireEvent.click(radio("approve"));
  fireEvent.keyDown(button("Send answer"), { key: "Enter", ctrlKey: true });
  const confirm = button("Confirm");
  expect(fireEvent.keyDown(confirm, { key: "Enter", repeat: true })).toBe(false);
  expect(s.calls.some(c => c.method === "POST")).toBe(false);
  if (method === "pointer") fireEvent.click(confirm, { detail: 1 });
  else if (fireEvent.keyDown(confirm, { key: "Enter", repeat: false })) fireEvent.click(confirm, { detail: 0 });
  await waitFor(() => expect(s.calls.filter(c => c.method === "POST")).toHaveLength(1));
});

it.each(["outside", "window blur", "edit"])("allows click-only confirmation after %s", async path => {
  const s = stubServer(c => c.method === "POST" ? [201, {}] : [200, c.url.endsWith("/a") ? a : envelope([a])]);
  render(<><input aria-label="Outside" /><DecisionsView client={s.client} mode="card" decisionId="a" /></>);
  await screen.findByRole("form");
  fireEvent.click(radio("approve"));
  fireEvent.keyDown(button("Send answer"), { key: "Enter", ctrlKey: true });
  if (path === "outside") {
    const other = screen.getByLabelText("Outside");
    other.focus();
    fireEvent.keyUp(other, { key: "Enter" });
  } else if (path === "window blur") fireEvent(window, new Event("blur"));
  else {
    fireEvent.change(screen.getByLabelText("Note (optional)"), { target: { value: "edited" } });
    fireEvent.click(button("Send answer"), { detail: 0 });
  }
  fireEvent.click(button("Confirm"), { detail: 0 });
  await act(async () => {});
  expect(s.calls.filter(c => c.method === "POST")).toHaveLength(1);
});

it.each(["outside", "section", "reveal"])("recovers only owned list focus: %s", async path => {
  let items = [a, makeCard({ id: "other", short_id: "d-other", view_flags: ["needs_attention"] })];
  const s = stubServer(() => [200, envelope(items)]);
  vi.useFakeTimers();
  try {
    render(<><input aria-label="Host" /><DecisionsView client={s.client} pollInterval={2} /></>);
    const poll = async () => { await act(async () => { await vi.advanceTimersByTimeAsync(2050); }); };
    await poll();
    if (path === "outside") {
      act(() => screen.getByTestId("card-d-a").focus());
      const host = screen.getByLabelText("Host");
      act(() => { host.focus(); host.blur(); });
      items = items.slice(1);
      await poll();
      expect(document.body).toHaveFocus();
    } else if (path === "section") {
      act(() => button("Show Needs attention").focus());
      items = [a];
      await poll();
      expect(button("History (0)")).toHaveFocus();
    } else {
      items = [...items, b];
      await poll();
      const reveal = button("1 new, show");
      act(() => reveal.focus());
      if (fireEvent.keyDown(reveal, { key: "Enter" })) fireEvent.click(reveal, { detail: 0 });
      expect(button("Show Needs attention")).toHaveFocus();
      expect(screen.getByTestId("card-d-b")).toBeVisible();
    }
  } finally { vi.useRealTimers(); }
});

it("opens a list row only for plain noncomposing Enter", async () => {
  const s = stubServer(() => [200, envelope([a])]);
  const open = vi.fn();
  render(<DecisionsView client={s.client} onOpen={open} />);
  const row = await screen.findByTestId("card-d-a");
  for (const flag of ["metaKey", "ctrlKey", "shiftKey", "altKey", "isComposing"]) {
    fireEvent.keyDown(row, { key: "Enter", [flag]: true });
    expect(open).not.toHaveBeenCalled();
  }
  fireEvent.keyDown(row, { key: "Enter" });
  expect(open).toHaveBeenCalledTimes(1);
});
