import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { SafeMarkdown } from "../SafeMarkdown";
import { sanitizeHTML, markdownToHTML } from "../safeMarkdown.utils";

/**
 * SafeMarkdown tests per MTIX-9.5.2.
 * Tests markdown rendering and XSS sanitization.
 */

describe("SafeMarkdown", () => {
  it("renders headings", () => {
    render(<SafeMarkdown content="# Hello World" />);

    const md = screen.getByTestId("safe-markdown");
    expect(md.innerHTML).toContain("<h1>");
    expect(md.innerHTML).toContain("Hello World");
  });

  it("renders code blocks", () => {
    const content = "```go\nfunc main() {}\n```";
    render(<SafeMarkdown content={content} />);

    const md = screen.getByTestId("safe-markdown");
    expect(md.innerHTML).toContain("<pre><code");
    expect(md.innerHTML).toContain("func main()");
  });

  it("renders lists", () => {
    render(<SafeMarkdown content="- Item 1\n- Item 2" />);

    const md = screen.getByTestId("safe-markdown");
    expect(md.innerHTML).toContain("<li>");
    expect(md.innerHTML).toContain("Item 1");
    expect(md.innerHTML).toContain("Item 2");
  });

  it("renders links with target=_blank and rel=noopener", () => {
    render(
      <SafeMarkdown content="[Click here](https://example.com)" />,
    );

    const md = screen.getByTestId("safe-markdown");
    expect(md.innerHTML).toContain('target="_blank"');
    expect(md.innerHTML).toContain('rel="noopener noreferrer"');
    expect(md.innerHTML).toContain("https://example.com");
  });

  it("sanitizes <script> tags", () => {
    const result = sanitizeHTML("<script>alert('xss')</script><p>Safe</p>");
    expect(result).not.toContain("<script>");
    expect(result).not.toContain("alert");
    expect(result).toContain("<p>Safe</p>");
  });

  it("sanitizes onerror event handlers", () => {
    const result = sanitizeHTML('<img src="x" onerror="alert(1)">');
    expect(result).not.toContain("onerror");
    expect(result).not.toContain("alert");
  });

  it("sanitizes javascript: URLs", () => {
    const result = sanitizeHTML(
      '<a href="javascript:alert(1)">Click</a>',
    );
    expect(result).not.toContain("javascript:");
  });

  it("sanitizes data: URLs", () => {
    const result = sanitizeHTML(
      '<a href="data:text/html,<script>alert(1)</script>">Click</a>',
    );
    expect(result).not.toContain("data:");
  });

  it("allows https:// images", () => {
    const md = "![Alt](https://example.com/image.png)";
    const html = markdownToHTML(md);
    expect(html).toContain("<img");
    expect(html).toContain("https://example.com/image.png");
  });

  it("blocks non-https images", () => {
    const md = "![Alt](http://example.com/image.png)";
    const html = markdownToHTML(md);
    expect(html).not.toContain("<img");
  });

  it("renders bold and italic", () => {
    const md = "**bold** and *italic*";
    const html = markdownToHTML(md);
    expect(html).toContain("<strong>bold</strong>");
    expect(html).toContain("<em>italic</em>");
  });

  it("renders blockquotes", () => {
    const md = "> Important quote";
    const html = markdownToHTML(md);
    expect(html).toContain("<blockquote>");
  });

  it("renders horizontal rules", () => {
    const md = "---";
    const html = markdownToHTML(md);
    expect(html).toContain("<hr>");
  });

  it("strips iframe tags", () => {
    const result = sanitizeHTML(
      '<iframe src="https://evil.com"></iframe><p>Safe</p>',
    );
    expect(result).not.toContain("<iframe");
    expect(result).toContain("<p>Safe</p>");
  });

  it("strips onclick handlers", () => {
    const result = sanitizeHTML(
      '<button onclick="alert(1)">Click</button>',
    );
    expect(result).not.toContain("onclick");
  });
});

it.each([true, false])("preserves identifier punctuation and code with decisionLinks=%s", decisionLinks => {
  const content = [
    "MTIX_AUTHOR_ID long_sample_label a*b*c A__B__C a**b**c 東京_値_名",
    "_one_two_ *three* **four** __five__",
    "`_literal_ **literal**`",
    "```txt", "MTIX_AUTHOR_ID *literal* [code](https://example.org)", "```",
  ].join("\n");
  render(<SafeMarkdown content={content} decisionLinks={decisionLinks} images={false} />);
  const md = screen.getByTestId("safe-markdown");
  expect(md).toHaveTextContent(content.split("\n")[0] ?? "");
  expect(Array.from(md.querySelectorAll("em"), el => el.textContent)).toEqual(["one_two", "three"]);
  expect(Array.from(md.querySelectorAll("strong"), el => el.textContent)).toEqual(["four", "five"]);
  expect(md.querySelector("code")).toHaveTextContent("_literal_ **literal**");
  expect(md.querySelector("pre code")).toHaveTextContent("MTIX_AUTHOR_ID *literal* [code](https://example.org)");
  expect(md.querySelector("code a, code strong, code em")).toBeNull();
});

it("retains each decision list's first number", () => {
  render(<SafeMarkdown content={"7. First\n8. Second\n\n13) Next"} decisionLinks />);
  const lists = screen.getAllByRole("list");
  expect(lists[0]).toHaveAttribute("start", "7");
  expect(lists[0]?.children).toHaveLength(2);
  expect(lists[1]).toHaveAttribute("start", "13");
});

it.each([true, false])("keeps word underscores beside emphasis with decisionLinks=%s", decisionLinks => {
  const names = "Read (long_sample_label), a_b_c; اسم_طويل_هنا.";
  const content = names + " _word_ __init__ *yes* a*b*c `_code_ a_b_c`";
  render(<SafeMarkdown content={content} decisionLinks={decisionLinks} />);
  const md = screen.getByTestId("safe-markdown");
  expect(md.textContent).toBe(names + " word init yes a*b*c _code_ a_b_c");
  expect(Array.from(md.querySelectorAll("em"), el => el.textContent)).toEqual(["word", "yes"]);
  expect(md.querySelector("strong")).toHaveTextContent("init");
  expect(md.querySelector("code")).toHaveTextContent("_code_ a_b_c");
});

it.each([true, false])("keeps underscores in a link address literal with decisionLinks=%s", decisionLinks => {
  const address = "https://example.org/_word_/long_sample_label?key=__init__";
  render(<SafeMarkdown content={"[a_b_c _label_](" + address + ")"} decisionLinks={decisionLinks} />);
  const link = screen.getByRole("link", { name: decisionLinks ? "a_b_c label (example.org)" : "a_b_c label" });
  expect(link).toHaveAttribute("href", address);
  expect(link.querySelector("em")).toHaveTextContent("label");
});

for (const decisionLinks of [true, false]) {
  it.each(["a_*word*_b", "a_**word**_b", "*word*", "**word**", "__word__"])(
    "preserves the destination %s with decisionLinks=" + decisionLinks, path => {
      const url = "https://example.org/" + path;
      const code = "[example](" + url + ")";
      const content = "[*label*](" + url + ") ![](" + url + "/image) `" + code + "`";
      render(<SafeMarkdown content={content} decisionLinks={decisionLinks} images={false} />);
      const links = screen.getAllByRole("link");
      expect(links.map(link => link.getAttribute("href"))).toEqual([url, url + "/image"]);
      expect(links[0]?.querySelector("em")).toHaveTextContent("label");
      expect(links[1]?.textContent).toBe(decisionLinks ? "image (example.org)" : "image");
      expect(screen.getByTestId("safe-markdown").querySelector("code")?.textContent).toBe(code);
    },
  );
}
