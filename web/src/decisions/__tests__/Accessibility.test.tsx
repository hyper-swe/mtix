import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { DecisionsView } from "../DecisionsView";
import { envelope, makeCard, stubServer, NOW } from "./testkit";

const cards = ["a", "b"].map(id => makeCard({ id, short_id: "d-" + id, question: "Question " + id,
  links: [{ kind: "doc", url: "https://docs.test", label: "Guide" }] }));
function start(refuse = false) {
  const onAnswered = vi.fn();
  const s = stubServer(c => {
    if (c.method === "POST") return refuse
      ? [422, { error: { code: "INVALID_INPUT", message: "Check input" } }]
      : [201, { state: "answered" }];
    return [200, cards.find(card => c.url.endsWith("/" + card.id)) ?? envelope(cards, { synced_at: NOW })];
  });
  render(<DecisionsView client={s.client} transport="poll" onAnswered={onAnswered} />);
  return onAnswered;
}

const press = (key: string, ctrlKey = false) => fireEvent.keyDown(document.activeElement as HTMLElement, { key, ctrlKey });
const button = (name: string) => screen.getByRole("button", { name });
const radio = (name: string) => screen.getByRole("radio", { name: new RegExp("from asker: " + name + " End of option") });

it("moves through rows, answer controls, confirmation and back with scoped keys", async () => {
  const answered = start();
  const first = await screen.findByRole("article", { name: "Question a" });
  const second = screen.getByRole("article", { name: "Question b" });
  expect(first).toHaveAccessibleDescription(/Asked by/);
  expect(button("Open d-a")).toHaveAttribute("type", "button");
  act(() => first.focus());
  press("j");
  expect(second).toHaveFocus();
  press("k");
  expect(first).toHaveFocus();
  press("Enter");
  await waitFor(() => expect(screen.getByRole("heading", { level: 2, name: "Start of question from asker: Question a End of question from asker." })).toHaveFocus());
  expect(screen.getByRole("article")).toHaveAccessibleDescription(/Asked by/);
  press("a");
  expect(radio("approve")).toHaveFocus();
  press("2");
  expect(radio("directive")).toBeChecked();
  const input = screen.getByRole("textbox", { name: "Input" });
  const note = screen.getByRole("textbox", { name: /Note/ });
  const send = button("Send answer");
  const form = screen.getByRole("form", { name: "Answer" });
  const controls = [radio("approve"), radio("directive"), radio("decline"),
    button("My own answer"),
    within(form).getByRole("link", { name: /Guide End of link label from asker\. at docs.test/ }), input, note, send];
  expect(Array.from(form.querySelectorAll("input,textarea,a[href],button"))).toEqual(controls);
  controls.forEach(control => expect(control.tabIndex).toBe(0));
  expect(send).toHaveAccessibleDescription(/required input/);
  expect(button("Set aside")).toBeEnabled();
  input.focus();
  press("1");
  press("?");
  expect(radio("directive")).toBeChecked();
  expect(input).toHaveFocus();
  fireEvent.change(input, { target: { value: "wait" } });
  press("Enter", true);
  fireEvent.keyUp(button("Confirm"), { key: "Enter", ctrlKey: true });
  expect(button("Confirm")).toHaveFocus();
  expect(button("Cancel")).toBeEnabled();
  expect(answered).not.toHaveBeenCalled();
  // jsdom does not perform the browser's native button activation.
  fireEvent.click(button("Confirm"), { detail: 0 });
  await waitFor(() => expect(answered).toHaveBeenCalledWith("a"));
  fireEvent.click(button("Back to list"));
  await waitFor(() => expect(screen.getByRole("article", { name: "Question a" })).toHaveFocus());
});

it("describes sync and timeline times, toggles help and history, and disables single keys", async () => {
  start();
  const row = await screen.findByRole("article", { name: "Question a" });
  expect(screen.getByLabelText(NOW)).toHaveAttribute("datetime", NOW);
  act(() => row.focus());
  press("h");
  expect(button("History (0)")).toHaveAttribute("aria-expanded", "true");
  press("?");
  expect(screen.getByRole("region", { name: "Keyboard help" })).toHaveTextContent("Enter");
  press("?");
  const toggle = screen.getByRole("checkbox", { name: "Keyboard shortcuts" });
  fireEvent.click(toggle);
  act(() => row.focus());
  press("j");
  press("Enter");
  expect(row).toHaveFocus();
  expect(toggle).not.toBeChecked();
  fireEvent.click(button("Open d-a"));
  const timeline = await screen.findByRole("region", { name: "Timeline" });
  expect(within(timeline).getByRole("time")).toHaveAccessibleName("2026-10-30T07:01:12Z");
});

it("links the focused refusal to the input needing correction", async () => {
  start(true);
  fireEvent.click(await screen.findByText("Open d-b"));
  fireEvent.click(await screen.findByRole("radio", { name: /from asker: directive End of option/ }));
  const input = screen.getByLabelText("Input");
  fireEvent.change(input, { target: { value: "x" } });
  fireEvent.click(button("Send answer"));
  fireEvent.click(button("Confirm"));
  const alert = await screen.findByRole("alert");
  expect(alert).toHaveFocus();
  fireEvent.click(within(alert).getByRole("button", { name: "Go to input" }));
  expect(input).toHaveFocus();
});
