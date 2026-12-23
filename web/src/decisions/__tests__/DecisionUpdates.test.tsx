import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { SafeMarkdown } from "../../components/SafeMarkdown";
import { DecisionsView } from "../DecisionsView";
import { envelope, makeCard, stubServer, NOW } from "./testkit";

const a = makeCard({ id: "a", short_id: "d-a", question: "First?" });
const b = makeCard({ id: "b", short_id: "d-b", question: "Second?" });
const button = (name: string) => screen.getByRole("button", { name });
afterEach(() => { vi.useRealTimers(); });

it("shows safe hosts in context, images and notes without changing ordinary markdown", async () => {
  const context = "[blocked](http://remote.test) [ok](http://localhost:80) ![photo](https://bücher.test/a)";
  const answers = ["yes", "later", "now"].map(id => ({
    id, note: id + " ![pic](https://note.test/p)", answer_form: "free_text" as const, option: null, input_value: null,
    status: "conflicting" as const, decider: a.asker, channel: "web",
  }));
  const card = makeCard({ ...a, context, answers, state: "conflicted",
    timeline: answers.map(x => ({ event_id: x.id, kind: "answer", author: "me" })) });
  const s = stubServer(c => [200, c.url.endsWith("/a") ? card : envelope([card])]);
  render(<><SafeMarkdown content={context} /><DecisionsView client={s.client} mode="card" decisionId="a" /></>);
  const article = await screen.findByRole("article");
  expect(screen.getAllByRole("link", { name: "blocked" })).toHaveLength(1);
  expect(article.querySelector("img")).toBeNull();
  expect(article.querySelector('a[href^="http://remote.test"]')).toBeNull();
  const photo = within(article).getByRole("link", { name: /photo.*xn--bcher-kva.test/ });
  expect(photo).toHaveAttribute("title", "bücher.test");
  expect(photo).toHaveAttribute("rel", "noopener noreferrer");
  expect(within(article).getByRole("link", { name: /ok.*localhost/ })).toBeInTheDocument();
  expect(article).toHaveTextContent("3 valid answers");
  for (const name of ["Timeline", "Conflicting answers"]) {
    const region = screen.getByRole("region", { name });
    for (const x of answers) expect(region).toHaveTextContent(x.id + " pic");
  }
});

it.each(["Acknowledge", "Acknowledge attention", "Set aside", "Confirm"])("%s refreshes without false answer events", async action => {
  const onAnswered = vi.fn();
  let card = makeCard({ ...a, view_flags: ["needs_attention", "closed_without_your_answer"] });
  const s = stubServer(c => {
    if (c.method === "POST") { card = { ...card, question: "Updated?" }; return [200, { state: "answered" }]; }
    return [200, c.url.endsWith("/a") ? card : envelope([card])];
  });
  render(<DecisionsView client={s.client} mode="card" decisionId="a" onAnswered={onAnswered} />);
  await screen.findByRole("article");
  if (action === "Confirm") {
    fireEvent.click(screen.getByRole("radio", { name: /from asker: approve End of option/ }));
    fireEvent.click(button("Send answer"));
  }
  fireEvent.click(button(action));
  await screen.findByText("Updated?");
  expect(s.calls.filter(c => c.url.split("?")[0]?.endsWith("/decisions"))).toHaveLength(2);
  expect(s.calls.filter(c => c.url.includes("activity=")).map(c => c.url)).toEqual(["/api/v1/decisions?activity=open"]);
  expect(onAnswered).toHaveBeenCalledTimes(action === "Confirm" ? 1 : 0);
});

it("follows cursors with filters and preserves Back when a selected card disappears", async () => {
  let gone = false;
  const s = stubServer(({ url }) => {
    if (url.endsWith("/b")) return gone ? [404, { error: "Gone" }] : [200, { ...b, question: "Detail?" }];
    return url.endsWith("?to=founder&cursor=next") ? [200, envelope(gone ? [] : [b])] :
      [200, envelope([a], { next_cursor: "next" })];
  });
  render(<DecisionsView client={s.client} filterTo="founder" pollInterval={2} />);
  fireEvent.click(await screen.findByText("Open d-b"));
  await screen.findByText("Detail?");
  gone = true;
  await waitFor(() => expect(screen.queryByText("Detail?")).toBeNull(), { timeout: 3500 });
  fireEvent.click(button("Back to list"));
  await screen.findByText("First?");
}, 6000);

it("keeps focus order on a rank change and announces ordinary arrivals until reveal", async () => {
  let items = [a, b];
  const s = stubServer(() => [200, envelope(items)]);
  vi.useFakeTimers();
  await act(async () => { render(<DecisionsView client={s.client} pollInterval={2} />); });
  const row = screen.getAllByRole("article")[0] as HTMLElement;
  act(() => row.focus());
  items = [a, { ...b, state: "conflicted" }, makeCard({ id: "c" })];
  await act(async () => { await vi.advanceTimersByTimeAsync(2100); });
  expect(screen.getAllByRole("article")[0]).toBe(row);
  expect(row).toHaveFocus();
  expect(screen.getByTestId("live-region")).toHaveTextContent(/1 new/);
  fireEvent.click(button("1 new, show"));
  expect(screen.getAllByRole("article")[0]).toHaveTextContent("Second?");
});

it("advances the server clock across repeated 304s and reprioritizes overdue cards", async () => {
  vi.useFakeTimers();
  const due = { ...b, deadline: new Date(Date.parse(NOW) + 3500).toISOString() };
  const s = stubServer(c => c.headers["If-None-Match"] ? [304, null] : [200, envelope([a, due]), { ETag: "same" }]);
  await act(async () => { render(<DecisionsView client={s.client} pollInterval={2} />); });
  await act(async () => { await vi.advanceTimersByTimeAsync(2100); });
  expect(screen.queryByText(/OVERDUE/)).toBeNull();
  await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
  expect(s.calls).toHaveLength(3);
  expect(screen.getAllByRole("article")[0]).toHaveTextContent(/Second.*OVERDUE/);
});

it("clears the draft and review evidence on a viewer change", async () => {
  vi.useFakeTimers();
  let id = "first";
  const card = makeCard({ ...a, links: [{ kind: "review", url: "https://review.test", open_before_answer: true }] });
  const s = stubServer(c => [200, c.url.endsWith("/a") ? card : envelope([card], { viewer: { id, channel: "web", kind: "user" } })]);
  await act(async () => { render(<DecisionsView client={s.client} mode="card" decisionId="a" pollInterval={2} />); });
  fireEvent.click(screen.getByRole("link"));
  fireEvent.change(screen.getByRole("textbox"), { target: { value: "draft" } });
  id = "second";
  await act(async () => { await vi.advanceTimersByTimeAsync(2100); });
  expect(screen.getByRole("textbox")).toHaveValue("");
  fireEvent.click(screen.getByRole("radio", { name: /from asker: approve End of option/ }));
  expect(button("Send answer")).toHaveAccessibleDescription(/open the required/);
});
