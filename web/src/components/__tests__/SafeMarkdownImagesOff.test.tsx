/** images={false} renders an image as a link (ADR-008 section 6.4): MTIX-219.20. */
import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { SafeMarkdown } from "../SafeMarkdown";
import { markdownToHTML } from "../safeMarkdown.utils";

describe("SafeMarkdown images off", () => {
  it.each([
    ["![cat](https://x.test/c.png)", 'href="https://x.test/c.png"', ">cat<"],
    ["![](https://x.test/c.png)", 'href="https://x.test/c.png"', ">image<"],
  ])("renders %s as a link", (md, href, text) => {
    const html = markdownToHTML(md, { images: false });
    expect(html).not.toContain("<img");
    expect(html).toContain(href);
    expect(html).toContain(text);
  });
  it("still strips a raw img tag and javascript images", () => {
    const html = markdownToHTML("![x](javascript:alert(1)) <img src=https://x.test/a.png>", { images: false });
    expect(html).not.toContain("<img");
    expect(html).not.toContain("javascript:");
  });
  it("keeps images on by default", () => {
    expect(markdownToHTML("![cat](https://x.test/c.png)")).toContain("<img");
  });
  it("passes the prop through the component", () => {
    const { container } = render(<SafeMarkdown content="![cat](https://x.test/c.png)" images={false} />);
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector("a")).not.toBeNull();
  });
});
