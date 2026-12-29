import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { DecisionsView } from "../DecisionsView";
import { DecisionApiError } from "../api";
import { envelope, makeCard, stubServer } from "./testkit";

const card = makeCard();
const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
const tick = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
afterEach(() => { vi.useRealTimers(); });

it.each([
  ["BUSY", "DECISIONS_UNAVAILABLE", "DECISIONS_UNAVAILABLE"],
  ["DECISIONS_UNAVAILABLE", "BUSY", "DECISIONS_UNAVAILABLE"],
  ["SESSION_REQUIRED", "DECISIONS_UNAVAILABLE", "DECISIONS_UNAVAILABLE"],
  ["DECISIONS_UNAVAILABLE", "SESSION_REQUIRED", "SESSION_REQUIRED"],
  ["BUSY", "INVALID_OPTION", "INVALID_OPTION"],
])("arbitrates %s then %s as %s", async (first, second, expected) => {
  vi.useFakeTimers();
  for (const order of [[0, 1], [1, 0]]) {
    const s = stubServer(c => [200, c.url.split("?")[0]?.endsWith("/decisions") ? envelope([card]) : card]);
    const attempts: Array<(error: Error) => void> = [];
    s.client.answer = () => new Promise((_, reject) => { attempts.push(reject); });
    const view = render(<DecisionsView client={s.client} mode="card" decisionId={card.id} transport="poll" />);
    await tick(0);
    fireEvent.click(screen.getByRole("radio", { name: "approve" }));
    click("Send answer");
    click("Confirm");
    await tick(30001);
    click("Send again");
    click("Confirm");
    for (const index of order) {
      const code = index === 0 ? first : second;
      const status = code === "SESSION_REQUIRED" ? 401 : code === "INVALID_OPTION" ? 422 : 503;
      await act(async () => { attempts[index]?.(new DecisionApiError(status, code, "Not saved", "")); });
    }
    await tick(10001);
    expect(screen.getByRole("alert")).toHaveTextContent(expected);
    const send = screen.getByRole("button", { name: "Send answer" });
    if (expected === "DECISIONS_UNAVAILABLE") {
      const advice = /copy your text and reload the page when answers are allowed again/i;
      expect(screen.getByText(advice)).toBeVisible();
      expect(send).toHaveAccessibleDescription(advice);
    }
    if (expected !== "INVALID_OPTION") {
      expect(send).toHaveAttribute("aria-disabled", "true");
      fireEvent.click(send);
      expect(screen.queryByText("Confirm")).toBeNull();
    }
    expect(attempts).toHaveLength(2);
    view.unmount();
  }
});
