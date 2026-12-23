/** Hostile content on a card (ADR-008 6.4, 6.5, 6.8): MTIX-219.20. */
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { DecisionsView } from "../DecisionsView";
import { envelope, makeCard, stubServer } from "./testkit";

const hostile = makeCard({
  question: "\u001b[31mDrop <img src=x onerror=alert(1)> table?\u001b[0m",
  asker: { id: "evil\u0007agent", kind: "agent" },
  context: "![track](https://tracker.test/p.png)\n\n[click](javascript:alert(1))\n\n<script>alert(1)</script>",
  options: [{ id: "a", label: "<b>approve</b>\u001b[1m", consequence: "<i>x</i>" }],
  links: [{ kind: "doc", url: "javascript:alert(1)", label: "evil" }, { kind: "doc", url: "http://example.com/x", label: "plain http" },
    { kind: "doc", url: "https://аpple.com/login", label: "apple.com" }],
});

describe("hostile card", () => {
  const draw = () => {
    const s = stubServer((c) => [200, /decisions(?:\?|$)/.test(c.url) ? envelope([hostile]) : hostile]);
    return render(<DecisionsView client={s.client} transport="poll" mode="card" decisionId={hostile.id} />);
  };

  it("renders question, asker, labels and consequences as plain text without escapes or markup", async () => {
    const { container } = draw();
    await screen.findByRole("heading", { level: 2 });
    expect(screen.getByRole("heading", { level: 2 }).textContent).toBe("Drop <img src=x onerror=alert(1)> table?");
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector("script")).toBeNull();
    expect(container.innerHTML).not.toContain("\u001b");
    expect(container.querySelector("b, i")).toBeNull();
  });

  it("renders images in context as links, never as img, and drops javascript: links", async () => {
    const { container } = draw();
    await screen.findByRole("heading", { level: 2 });
    const ctx = screen.getByRole("region", { name: "Context" });
    expect(ctx.querySelector("img")).toBeNull();
    expect(ctx.querySelector('a[href="https://tracker.test/p.png"]')).not.toBeNull();
    expect(container.querySelector('a[href^="javascript:"]')).toBeNull();
    expect(ctx.querySelector("script")).toBeNull();
  });

  it("refuses non-loopback http and javascript links and shows the ASCII host of a lookalike", async () => {
    const { container } = draw();
    await screen.findByRole("heading", { level: 2 });
    expect(container.querySelectorAll("a[href]:not([href^='https://tracker'])").length).toBe(1);
    expect(screen.getAllByText(/link not allowed/)).toHaveLength(2);
    expect(screen.getByText("xn--pple-43d.com")).toBeInTheDocument();
  });
});
