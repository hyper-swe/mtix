import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { DecisionsApp } from "../DecisionsApp";
import { DecisionsView } from "../DecisionsView";
import { DecisionApiError, type DecisionsClient } from "../api";
import type { DecisionList, DecisionCard } from "../types";
import { envelope, makeCard, stubServer } from "./testkit";

const card = makeCard({ id: "a", short_id: "d-a", question: "First?" });
const page = envelope([card]);
const other = envelope([card], { viewer: { id: "other", kind: "user", channel: "web" } });
const refusal = new DecisionApiError(422, "INVALID_OPTION", "Try again", "");
const failure = new DecisionApiError(503, "TEMP", "Try again", "");
function pending<T>() {
  let resolve: (t: T) => void = () => {};
  let reject: (e: Error) => void = () => {};
  const promise = new Promise<T>((ok, fail) => { resolve = ok; reject = fail; });
  return { promise, resolve, reject };
}
const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
const tick = async (ms = 2000) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
const draft = () => {
  fireEvent.click(screen.getByRole("radio", { name: /from asker: approve End of option/ }));
  fireEvent.change(screen.getByRole("textbox"), { target: { value: "my draft" } });
};
function sendDraft() {
  draft();
  click("Send answer");
  click("Confirm");
}
function client() {
  return { ...stubServer(() => [500, {}]).client,
    list: vi.fn<DecisionsClient["list"]>().mockResolvedValue(page),
    show: vi.fn<DecisionsClient["show"]>().mockResolvedValue(card),
    answer: vi.fn<DecisionsClient["answer"]>().mockResolvedValue({ id: "a", event_id: "x", state: "answered", idempotent: false }),
    setAside: vi.fn<DecisionsClient["setAside"]>().mockResolvedValue(undefined) };
}
async function mount(c: DecisionsClient, list = false, onAnswered = vi.fn()) {
  const result = render(<DecisionsView client={c} mode={list ? "list" : "card"} decisionId="a"
    transport="poll" pollInterval={2} onAnswered={onAnswered} />);
  await tick(0);
  return result;
}
beforeEach(() => { vi.useFakeTimers(); });
afterEach(() => { vi.useRealTimers(); vi.restoreAllMocks(); });

it.each(["first", "later"])("invalidates a confirmation at the %s changed viewer page before another failure", async where => {
  const c = client();
  const linked = { ...card, links: [{ kind: "review", url: "https://review.test", open_before_answer: true }] };
  c.show.mockResolvedValue(linked);
  await mount(c);
  draft();
  fireEvent.click(screen.getByRole("link"));
  click("Send answer");
  expect(screen.getByText("Confirm")).toBeEnabled();
  const retry = pending<DecisionList>();
  c.list.mockResolvedValueOnce({ ...(where === "first" ? other : page), next_cursor: "next" });
  if (where === "later") c.list.mockResolvedValueOnce(other);
  c.list.mockRejectedValueOnce(failure).mockReturnValueOnce(retry.promise).mockResolvedValue(other);
  await tick();
  expect(screen.queryByText("Confirm")).toBeNull();
  expect(screen.queryByDisplayValue("my draft")).toBeNull();
  expect(c.answer).not.toHaveBeenCalled();
  await tick();
  await act(async () => { retry.resolve(other); });
  await tick();
  draft();
  expect(screen.getByText(/open the required review page/)).toBeInTheDocument();
});

it.each(["list", "show"] as const)("keeps the draft, focus and retry key across a transient %s failure", async method => {
  const c = client();
  c.answer.mockRejectedValueOnce(refusal);
  await mount(c);
  sendDraft();
  await tick(0);
  const field = screen.getByRole("textbox");
  field.focus();
  c[method].mockRejectedValueOnce(failure);
  await tick();
  expect(field).toHaveFocus();
  expect(field).toHaveValue("my draft");
  expect(screen.getByText(/stale/i)).toBeVisible();
  expect(screen.getByText("Send answer")).toHaveAttribute("aria-disabled", "true");
  fireEvent.click(screen.getByText("Set aside"));
  expect(c.setAside).not.toHaveBeenCalled();
  await tick();
  click("Send answer");
  click("Confirm");
  expect(c.answer.mock.calls[1]?.[1].request_key).toEqual(c.answer.mock.calls[0]?.[1].request_key);
});

it("coalesces a slow page and a slower detail, blocking immediately on closure", async () => {
  const c = client();
  const slow = pending<DecisionList>(), detail = pending<DecisionCard>();
  c.list.mockReturnValueOnce(slow.promise);
  c.show.mockReturnValueOnce(detail.promise);
  await mount(c);
  await tick(6100);
  expect(c.list).toHaveBeenCalledTimes(1);
  await act(async () => { slow.resolve(page); });
  await tick(4100);
  expect(c.show).toHaveBeenCalledTimes(1);
  await act(async () => { detail.resolve(card); });
  expect(c.list).toHaveBeenCalledTimes(2);
  draft();
  const next = pending<DecisionCard>();
  c.list.mockResolvedValueOnce(envelope([{ ...card, state: "withdrawn" }]));
  c.show.mockReturnValueOnce(next.promise);
  await tick();
  fireEvent.click(screen.getByText("Send answer"));
  expect(screen.queryByText("Confirm")).toBeNull();
});

it.each(["before", "during"])("never starts hidden reads: hide %s page one", async when => {
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(when === "before");
  const c = client();
  const slow = pending<DecisionList>();
  c.list.mockReturnValueOnce(slow.promise);
  await mount(c);
  const count = when === "before" ? 0 : 1;
  expect(c.list).toHaveBeenCalledTimes(count);
  hidden.mockReturnValue(true);
  fireEvent(document, new Event("visibilitychange"));
  await act(async () => { slow.resolve({ ...page, next_cursor: "next" }); });
  await tick();
  expect(c.list).toHaveBeenCalledTimes(count);
  expect(c.show).not.toHaveBeenCalled();
  hidden.mockReturnValue(false);
  fireEvent(document, new Event("visibilitychange"));
  await tick(0);
  expect(c.show).toHaveBeenCalledTimes(1);
});

it("does not refresh a removed scope after an acknowledgement", async () => {
  const c = client(), ack = pending<undefined>();
  c.setAside.mockReturnValueOnce(ack.promise);
  const view = await mount(c);
  click("Set aside");
  view.unmount();
  await act(async () => { ack.resolve(undefined); });
  expect(c.list).toHaveBeenCalledTimes(1);
});

it.each(["Back", "failure", "replacement"])("owns a confirmed answer across %s", async path => {
  const c = client(), posted = pending<Awaited<ReturnType<DecisionsClient["answer"]>>>();
  c.answer.mockReturnValueOnce(posted.promise);
  const notify = vi.fn();
  const view = await mount(c, true, notify);
  click("Open d-a");
  await tick(0);
  sendDraft();
  if (path === "Back") click("Back to list");
  if (path === "replacement") view.rerender(<DecisionsView client={client()} onAnswered={notify} />);
  if (path === "failure") { c.show.mockRejectedValueOnce(failure); await tick(); }
  await act(async () => { posted.resolve({ id: "a", event_id: "x", state: "answered", idempotent: false }); });
  expect(notify).toHaveBeenCalledTimes(path === "replacement" ? 0 : 1);
});

it.each(["success", "failure"])("keeps a late exchange %s tied to the original base", async outcome => {
  const old = client(), next = client(), exchange = pending<undefined>();
  old.exchangeSession = vi.fn(() => exchange.promise);
  next.exchangeSession = vi.fn(async () => {});
  const hash = "#token=abcdefghijklmnop";
  const view = render(<DecisionsApp client={old} apiBase="/old" hash={hash} transport="poll" />);
  expect(old.list).not.toHaveBeenCalled();
  view.rerender(<DecisionsApp client={next} apiBase="/new" hash={hash} transport="poll" />);
  await act(async () => { if (outcome === "success") exchange.resolve(undefined); else exchange.reject(failure); });
  expect(next.exchangeSession).not.toHaveBeenCalled();
  expect(next.list).toHaveBeenCalledTimes(1);
  expect(screen.queryByRole("alert")).toBeNull();
});

it("pins focused placement across section changes and secondary reordering", async () => {
  const c = client();
  const b = makeCard({ id: "b", short_id: "d-b", view_flags: ["needs_attention"] });
  const d = { ...b, id: "d", short_id: "d-d" };
  c.list.mockResolvedValueOnce(envelope([card, b, d])).mockResolvedValue(envelope([d, b, { ...card, view_flags: ["needs_attention"] }]));
  await mount(c, true);
  const section = screen.getByRole("region", { name: "Needs attention" });
  fireEvent.click(within(section).getByRole("button"));
  const row = screen.getByTestId("card-d-a");
  act(() => row.focus());
  await tick();
  expect(row).toHaveFocus();
  expect(within(section).getAllByRole("article")).toEqual([screen.getByTestId("card-d-b"), screen.getByTestId("card-d-d")]);
  act(() => row.blur());
  expect(within(section).getAllByRole("article")[0]).toBe(screen.getByTestId("card-d-d"));
});

it.each(["list", "show"] as const)("times out a stuck %s, resumes polling and ignores its late response", async method => {
  const c = client();
  render(<DecisionsView client={c} mode="card" decisionId="a" transport="poll" pollInterval={11} />);
  await tick(0);
  draft();
  const slowList = pending<DecisionList>();
  const slowShow = pending<DecisionCard>();
  if (method === "list") c.list.mockReturnValueOnce(slowList.promise);
  else c.show.mockReturnValueOnce(slowShow.promise);
  await tick(40999);
  expect(screen.queryByRole("alert")).toBeNull();
  await tick(2);
  expect(screen.getByRole("alert")).toHaveTextContent(/stale.*timed out/i);
  expect(screen.getByText("Send answer")).toHaveAttribute("aria-disabled", "true");
  expect(screen.getByRole("textbox")).toHaveValue("my draft");
  await tick(3000);
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.getByText("Send answer")).toHaveAttribute("aria-disabled", "false");
  await act(async () => {
    slowList.resolve(other);
    slowShow.resolve({ ...card, question: "Obsolete?" });
  });
  expect(screen.getByRole("textbox")).toHaveValue("my draft");
  expect(screen.getByRole("article")).toHaveAccessibleName("Start of question from asker: First? End of question from asker.");
  expect(c.list).toHaveBeenCalledTimes(3);
});

it.each(["navigation", "timeout"])("recovers from session %s without accepting a late result", async path => {
  const c = client(), delayed = pending<undefined>();
  const exchange = vi.fn<DecisionsClient["exchangeSession"]>(() => delayed.promise);
  c.exchangeSession = exchange;
  const original = location.href;
  try {
    history.replaceState(null, "", "#token=abcdefghijklmno_" + path);
    render(<DecisionsApp client={c} transport="poll" />);
    await tick(0);
    expect(exchange).toHaveBeenCalledTimes(1);
    if (path === "navigation") {
      history.replaceState(null, "", "#elsewhere");
      fireEvent(window, new Event("hashchange"));
    } else {
      await tick(9999);
      expect(c.list).not.toHaveBeenCalled();
    }
    await tick(1);
    expect(screen.getByRole("alert")).toHaveTextContent(/session/i);
    expect(screen.getByTestId("card-d-a")).toBeVisible();
    expect(exchange.mock.calls[0]?.[1]?.()).toBe(false);
    await act(async () => { delayed.resolve(undefined); });
    expect(location.hash).toBe(path === "navigation" ? "#elsewhere" : "");
    expect(exchange).toHaveBeenCalledTimes(1);
  } finally { history.replaceState(null, "", original); }
});

it.each(["remove", "resume"])("starts neither exchange nor socket while hidden: %s", async action => {
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
  const c = client(), close = vi.fn();
  c.exchangeSession = vi.fn(async () => {});
  const wsFactory = vi.fn(() => ({ close } as unknown as WebSocket));
  const view = render(<DecisionsApp client={c} hash="#token=abcdefghijklmnop" wsFactory={wsFactory} />);
  await tick(0);
  expect(c.exchangeSession).not.toHaveBeenCalled();
  expect(wsFactory).not.toHaveBeenCalled();
  expect(c.list).not.toHaveBeenCalled();
  if (action === "remove") view.unmount();
  hidden.mockReturnValue(false);
  fireEvent(document, new Event("visibilitychange"));
  await tick(0);
  const count = action === "remove" ? 0 : 1;
  expect(c.exchangeSession).toHaveBeenCalledTimes(count);
  expect(wsFactory).toHaveBeenCalledTimes(count);
  expect(c.list).toHaveBeenCalledTimes(count);
});

it("opens hints only while visible", async () => {
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
  const close = vi.fn(), wsFactory = vi.fn(() => ({ close } as unknown as WebSocket));
  render(<DecisionsApp client={client()} wsFactory={wsFactory} />);
  await tick(0);
  expect(wsFactory).not.toHaveBeenCalled();
  for (const value of [false, true, false]) {
    hidden.mockReturnValue(value);
    fireEvent(document, new Event("visibilitychange"));
    await tick(0);
  }
  expect(close).toHaveBeenCalledTimes(1);
  expect(wsFactory).toHaveBeenCalledTimes(2);
});

it.each(["reopen", "older read"])("blocks repeat submissions through %s until a new refresh", async path => {
  const c = client(), posted = pending<Awaited<ReturnType<DecisionsClient["answer"]>>>();
  const old = pending<DecisionCard>(), fresh = pending<DecisionList>();
  c.answer.mockReturnValueOnce(posted.promise);
  await mount(c, true);
  click("Open d-a");
  await tick(0);
  sendDraft();
  if (path === "reopen") {
    click("Back to list");
    click("Open d-a");
    await tick(0);
    draft();
    expect(screen.getByText("Send answer")).toHaveAttribute("aria-disabled", "true");
  }
  c.show.mockReturnValueOnce(old.promise);
  await tick();
  c.list.mockReturnValueOnce(fresh.promise);
  await act(async () => { posted.resolve({ id: "a", event_id: "x", state: "answered", idempotent: false }); });
  await act(async () => { old.resolve(card); });
  click("Send answer");
  expect(screen.queryByText("Confirm")).toBeNull();
  expect(c.answer).toHaveBeenCalledTimes(1);
  await act(async () => { fresh.resolve(page); });
  expect(screen.getByText("Send answer")).toHaveAttribute("aria-disabled", "true");
  expect(screen.getByText(/Answer sent:/)).toBeVisible();
});

it.each(["hide", "error", "outside"])("cancels confirmation without losing the draft or stealing focus: %s", async path => {
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
  const c = client();
  await mount(c);
  draft();
  click("Send answer");
  expect(screen.getByText("Confirm")).toHaveFocus();
  const field = screen.getByRole("textbox");
  if (path === "outside") field.focus();
  if (path === "hide") {
    hidden.mockReturnValue(true);
    fireEvent(document, new Event("visibilitychange"));
  } else { c.show.mockRejectedValueOnce(failure); await tick(); }
  expect(path === "outside" ? field : screen.getByText("Send answer")).toHaveFocus();
  field.focus();
  hidden.mockReturnValue(false);
  fireEvent(document, new Event("visibilitychange"));
  await tick();
  expect(screen.queryByText("Confirm")).toBeNull();
  expect(field).toHaveValue("my draft");
  expect(field).toHaveFocus();
});

it.each(["late success", "late refusal", "retry", "answered", "withdrawn"])("reconciles an unconfirmed answer across reopen: %s", async path => {
  const c = client(), posted = pending<Awaited<ReturnType<DecisionsClient["answer"]>>>();
  c.answer.mockReturnValueOnce(posted.promise);
  const notify = vi.fn();
  await mount(c, true, notify);
  click("Open d-a");
  await tick(0);
  sendDraft();
  await tick(29999);
  expect(screen.queryByText(/not confirmed/i)).toBeNull();
  await tick(2);
  expect(screen.getByText(/not confirmed/i)).toBeVisible();
  click("Back to list");
  click("Open d-a");
  await tick(0);
  expect(screen.getByDisplayValue("my draft")).toBeDisabled();
  expect(screen.getByRole("radio", { name: /from asker: approve End of option/ })).toBeDisabled();
  if (path === "answered" || path === "withdrawn") {
    c.show.mockResolvedValue({ ...card, state: path });
    await tick();
    expect(screen.queryByText(/not confirmed/i)).toBeNull();
    expect(screen.queryByText("Send again")).toBeNull();
  } else if (path === "late refusal") {
    await act(async () => { posted.reject(refusal); });
    expect(screen.getByRole("textbox")).toBeEnabled();
    expect(screen.getByRole("alert")).toHaveTextContent("Try again");
    expect(notify).not.toHaveBeenCalled();
  } else {
    if (path === "retry") {
      click("Send again");
      click("Confirm");
      await tick(0);
      expect(c.answer.mock.calls[1]).toEqual(c.answer.mock.calls[0]);
    }
    await act(async () => { posted.resolve({ id: "a", event_id: "x", state: "answered", idempotent: false }); });
    expect(notify).toHaveBeenCalledTimes(1);
    expect(screen.queryByText(/not confirmed/i)).toBeNull();
  }
});

it("uses a new request key for edited answers after refusal", async () => {
  const c = client();
  c.answer.mockRejectedValueOnce(refusal);
  await mount(c);
  sendDraft();
  await tick(0);
  fireEvent.change(screen.getByRole("textbox"), { target: { value: "different" } });
  click("Send answer");
  click("Confirm");
  await tick(0);
  expect(c.answer).toHaveBeenCalledTimes(2);
  expect(c.answer.mock.calls[1]?.[1].request_key).not.toBe(c.answer.mock.calls[0]?.[1].request_key);
});

const accepted = { id: "a", event_id: "x", state: "answered", idempotent: false };
async function unconfirmed() {
  const c = client(), original = pending<typeof accepted>(), retry = pending<typeof accepted>();
  c.answer.mockReturnValueOnce(original.promise).mockReturnValueOnce(retry.promise);
  const notify = vi.fn();
  await mount(c, false, notify);
  sendDraft();
  await tick(30001);
  click("Send again");
  return { c, original, retry, notify };
}

it.each(["answered", "refused"])("invalidates retry review when the submission becomes %s", async path => {
  const { c, original } = await unconfirmed();
  const old = screen.getByRole("button", { name: "Confirm" });
  if (path === "answered") {
    c.show.mockResolvedValue({ ...card, state: "answered" });
    await tick();
  } else await act(async () => { original.reject(refusal); });
  expect(screen.queryByText("Confirm")).toBeNull();
  fireEvent.click(old);
  expect(c.answer).toHaveBeenCalledTimes(1);
  click("Send answer");
  expect(screen.getByText("Confirm")).toBeVisible();
});

it.each(["original refused", "retry disconnected"])("keeps a sibling attempt alive: %s", async path => {
  const { c, original, retry, notify } = await unconfirmed();
  click("Confirm");
  const lost = path === "retry disconnected";
  await act(async () => {
    if (lost) retry.reject(new TypeError("connection lost"));
    else original.reject(refusal);
  });
  expect(screen.getByRole("textbox")).toBeDisabled();
  expect(c.answer.mock.calls[0]).toEqual(c.answer.mock.calls[1]);
  await act(async () => { (lost ? original : retry).resolve(accepted); });
  expect(notify).toHaveBeenCalledTimes(1);
});

it.each([new TypeError("offline"), new SyntaxError("invalid response"), failure,
  new DecisionApiError(400, "REQUEST_FAILED", "No envelope", "")])(
  "locks the original body on an unknown first outcome: %s", async error => {
    const c = client();
    c.answer.mockRejectedValueOnce(error);
    await mount(c);
    draft();
    click("Send answer");
    click("Confirm");
    await tick(0);
    expect(screen.getByDisplayValue("my draft")).toBeDisabled();
    click("Send again");
    click("Confirm");
    await tick(0);
    expect(c.answer.mock.calls[1]).toEqual(c.answer.mock.calls[0]);
  });

it("does not credit a read to this viewer but reports one late acceptance across attempts", async () => {
  const { c, original, retry, notify } = await unconfirmed();
  click("Confirm");
  c.show.mockResolvedValue({ ...card, state: "answered" });
  await tick(30001);
  expect(notify).not.toHaveBeenCalled();
  expect(screen.queryByText(/not confirmed/i)).toBeNull();
  await act(async () => { original.resolve(accepted); });
  expect(notify).toHaveBeenCalledTimes(1);
  expect(screen.getByText(/Answer sent:/)).toHaveTextContent("my draft");
  expect(screen.getByRole("button", { name: "Send answer" })).toHaveAttribute("aria-disabled", "true");
  await act(async () => { retry.resolve({ ...accepted, idempotent: true }); });
  expect(notify).toHaveBeenCalledTimes(1);
});

it("only unlocks a receipt for the refusal of that answer", async () => {
  const c = client();
  await mount(c);
  sendDraft();
  const refused = (id: string) => ({ id, status: "refused" as const, decider: { id: "founder", kind: "user" },
    option: "approve", input_value: null, note: "my draft", channel: "web" });
  c.show.mockResolvedValue({ ...card, answers: [refused("unrelated")] });
  await tick();
  expect(screen.getByText(/Answer sent:/)).toBeInTheDocument();
  c.show.mockResolvedValue({ ...card, answers: [refused("unrelated"), refused("x")] });
  await tick();
  expect(screen.queryByText(/Answer sent:/)).toBeNull();
  expect(screen.getByRole("textbox")).toBeEnabled();
});

it.each(["DECISIONS_UNAVAILABLE", "BUSY"])("handles a definite 503 %s after a successful read", async code => {
  const c = client();
  c.answer.mockRejectedValueOnce(new DecisionApiError(503, code, "Not written", ""));
  await mount(c);
  sendDraft();
  await tick();
  expect(screen.getByDisplayValue("my draft")).toBeEnabled();
  const buttons = screen.getAllByRole("button", { name: /^Send / });
  expect(buttons).toHaveLength(1);
  expect(buttons[0]).toHaveAccessibleName("Send answer");
  if (code === "DECISIONS_UNAVAILABLE") {
    expect(buttons[0]).toHaveAttribute("aria-disabled", "true");
    expect(buttons[0]).toHaveAccessibleDescription(/you cannot answer here/i);
    click("Send answer");
    expect(screen.queryByText("Confirm")).toBeNull();
    expect(c.answer).toHaveBeenCalledTimes(1);
  } else {
    click("Send answer");
    click("Confirm");
    await tick(0);
    expect(c.answer.mock.calls[1]).toEqual(c.answer.mock.calls[0]);
  }
});

it.each(["refusal first", "disconnect first", "accepted"])("retains a sibling refusal: %s", async order => {
  const { original, retry, notify } = await unconfirmed();
  click("Confirm");
  const disconnect = () => original.reject(new TypeError("lost"));
  const refuse = () => retry.reject(refusal);
  await act(async () => { if (order === "disconnect first") disconnect(); else refuse(); });
  expect(screen.getByRole("textbox")).toBeDisabled();
  expect(screen.queryByRole("alert")).toBeNull();
  if (order === "accepted") {
    await act(async () => { original.resolve(accepted); });
    expect(notify).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("alert")).toBeNull();
  } else {
    await act(async () => { if (order === "disconnect first") refuse(); else disconnect(); });
    expect(screen.getByRole("alert")).toHaveTextContent("Try again");
    expect(screen.getByDisplayValue("my draft")).toBeEnabled();
    expect(notify).not.toHaveBeenCalled();
  }
});

it.each([true, false])("keeps a saved receipt ahead of a concurrent refusal (saved first: %s)", async first => {
  const { c, original, retry, notify } = await unconfirmed();
  click("Confirm");
  const saved = new DecisionApiError(500, "INTERNAL_ERROR", "Answer saved", "Refresh", "event");
  await act(async () => { if (first) original.reject(saved); else retry.reject(refusal); });
  await act(async () => { if (first) retry.reject(refusal); else original.reject(saved); });
  await tick(0);
  expect(notify).toHaveBeenCalledTimes(1);
  expect(screen.queryByText(/Answer not confirmed/)).toBeNull();
  expect(screen.queryByText("Send again")).toBeNull();
  expect(screen.getByText(/Answer saved/)).toBeVisible();
  expect(c.answer).toHaveBeenCalledTimes(2);
});

it("explains recovery when a card response cannot identify the refused event", async () => {
  const c = client();
  const answer = { id: "created", decider: { id: "founder", kind: "user" },
    option: "approve", input_value: null, note: "my draft", channel: "web" };
  c.answer.mockResolvedValue({ ...card, state: "answered", answers: [] });
  await mount(c);
  sendDraft();
  c.show.mockResolvedValue({ ...card, answers: [{ ...answer, status: "refused" }] });
  await tick();
  expect(screen.getByText(/reload the page to answer again/i)).toBeVisible();
  expect(screen.getByRole("button", { name: "Send answer" })).toHaveAttribute("aria-disabled", "true");
});

const own = { id: "own", decider: { id: "founder", kind: "user" },
  option: "approve", input_value: null, note: "my draft", channel: "web" };

it("allows a fresh confirmed answer without reload when the card response identifies the refused answer", async () => {
  const c = client();
  const acceptedCard = makeCard({ ...card, state: "answered", answers: [own] });
  c.answer.mockResolvedValue(acceptedCard);
  await mount(c);
  sendDraft();
  c.show.mockResolvedValue(acceptedCard);
  await tick();
  expect(screen.getByRole("button", { name: "Send answer" })).toHaveAccessibleDescription(/asker to refuse/i);
  expect(screen.getByRole("textbox")).toBeDisabled();
  c.show.mockResolvedValue({ ...card, answers: [{ ...own, status: "refused" }] });
  await tick();
  expect(screen.getByRole("textbox")).toBeEnabled();
  fireEvent.change(screen.getByRole("textbox"), { target: { value: "Revised" } });
  click("Send answer");
  expect(c.answer).toHaveBeenCalledTimes(1);
  click("Confirm");
  expect(c.answer).toHaveBeenCalledTimes(2);
  expect(c.answer.mock.calls[1]?.[1].request_key).not.toBe(c.answer.mock.calls[0]?.[1].request_key);
});

it("does not offer to overwrite an active answer after reloading", async () => {
  const c = client();
  c.show.mockResolvedValue({ ...card, state: "answered", answers: [own] });
  await mount(c);
  expect(screen.getByText(/already answered/i)).toBeVisible();
  expect(screen.getByRole("textbox")).toBeDisabled();
  click("Send answer");
  expect(screen.queryByText("Confirm")).toBeNull();
  expect(c.answer).not.toHaveBeenCalled();
});

it.each(["duplicate", "different note", "different option", "different input", "different channel"])(
  "keeps an unidentified receipt locked after one refusal: %s", async scenario => {
    const c = client();
    const candidate = { ...own,
      note: scenario === "different note" ? "Other" : own.note,
      option: scenario === "different option" ? "decline" : own.option,
      input_value: scenario === "different input" ? "Other" : null,
      channel: scenario === "different channel" ? "terminal" : own.channel };
    const answers = scenario === "duplicate" ? [candidate, { ...candidate, id: "second" }] : [candidate];
    c.answer.mockResolvedValue({ ...card, state: "answered", answers });
    await mount(c);
    sendDraft();
    c.show.mockResolvedValue({ ...card, answers: [{ ...candidate, status: "refused" }] });
    await tick();
    expect(screen.getByText(/Answer sent:/)).toBeVisible();
    expect(screen.getByRole("textbox")).toBeDisabled();
    expect(screen.getByRole("button", { name: "Send answer" })).toHaveAttribute("aria-disabled", "true");
  });
