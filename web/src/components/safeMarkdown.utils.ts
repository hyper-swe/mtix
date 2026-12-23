/**
 * XSS-safe markdown → HTML engine for SafeMarkdown, per NFR-5.1 / MTIX-9.5.2.
 * Kept in its own module (no React) so it is independently testable and so the
 * component file only exports a component (react-refresh/only-export-components).
 * Strips: script, event handlers, javascript: URLs, data: URLs. Allows:
 * headings, paragraphs, lists, code blocks, links, bold, italic, blockquote,
 * hr, images (only https:// URLs).
 */

import { displayHost, plainText, safeLink } from "../decisions/format";

/** Validate only explicitly permitted absolute URL schemes (NFR-5.1). */
function permittedURL(value: string | null, protocols: readonly string[]): string | null {
  if (!value) return null;
  try {
    const url = new URL(value);
    return protocols.includes(url.protocol) ? value : null;
  } catch {
    return null;
  }
}

function permittedAttribute(tag: string, attribute: Attr): boolean {
  if (tag === "A") return attribute.name === "href";
  if (tag === "IMG") return attribute.name === "src" || attribute.name === "alt";
  return tag === "CODE" && attribute.name === "class" && /^language-\w+$/.test(attribute.value);
}

/** Rendering options. images:false renders an image as a link (ADR-008 section 6.4). */
export interface MarkdownOptions { images?: boolean; decisionLinks?: boolean }

/** Add trusted link/image attributes only after validating their URLs. */
function sanitizeURLAttributes(element: Element, tag: string, decisions = false): void {
  if (tag === "A") {
    const href = permittedURL(element.getAttribute("href"), ["http:", "https:", "mailto:"]);
    const safe = decisions && href ? safeLink(href) : null;
    if (safe) {
      element.append(" (" + safe.host + ")");
      element.setAttribute("title", displayHost(safe.host));
    }
    if (href === null || (decisions && !safe)) {
      element.removeAttribute("href");
    } else {
      element.setAttribute("href", safe?.href ?? href);
      element.setAttribute("target", "_blank");
      element.setAttribute("rel", "noopener noreferrer");
    }
  } else if (tag === "IMG") {
    const src = permittedURL(element.getAttribute("src"), ["https:"]);
    if (src === null) {
      element.remove();
    } else {
      element.setAttribute("src", src);
      element.setAttribute("loading", "lazy");
    }
  }
}

/**
 * Sanitize parsed DOM with an element/attribute allowlist per NFR-5.1.
 * Parsed nodes remain in an inert template until the cleaned HTML is used.
 */
export function sanitizeHTML(html: string, options: MarkdownOptions = {}): string {
  const template = document.createElement("template");
  template.innerHTML = html;
  const allowed = new Set([
    "A", "BLOCKQUOTE", "BR", "CODE", "EM", "H1", "H2", "H3", "H4", "H5", "H6",
    "HR", "LI", "OL", "P", "PRE", "STRONG", "UL",
  ]);
  if (options.images !== false) allowed.add("IMG");
  for (const element of template.content.querySelectorAll("*")) {
    const tag = element.tagName.toUpperCase();
    if (!allowed.has(tag) || element.namespaceURI !== "http://www.w3.org/1999/xhtml") {
      element.remove();
      continue;
    }
    for (const attribute of Array.from(element.attributes)) {
      if (options.decisionLinks && tag === "OL" && attribute.name === "start" && /^\d{1,9}$/.test(attribute.value)) continue;
      if (!permittedAttribute(tag, attribute)) element.removeAttribute(attribute.name);
    }
    sanitizeURLAttributes(element, tag, options.decisionLinks);
  }
  if (options.decisionLinks) {
    // Clean displayed text after parsing, never rewrite a link destination.
    const text = document.createTreeWalker(template.content, NodeFilter.SHOW_TEXT);
    for (let node = text.nextNode(); node; node = text.nextNode()) {
      node.nodeValue = plainText(node.nodeValue);
    }
  }
  return template.innerHTML;
}

/**
 * Convert markdown text to sanitized HTML.
 * Lightweight parser supporting common markdown elements.
 */
export function markdownToHTML(md: string, options: MarkdownOptions = {}): string {
  let html = md;

  // Escape raw HTML entities first (for text that isn't markdown syntax).
  // We'll re-introduce allowed HTML after parsing.
  html = html
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;");

  // Raw angle brackets have been escaped, so only these generated slots
  // can match below. Delay inserting escaped code until after inline markup.
  const codeBlocks: string[] = [];
  html = html.replace(/```(\w+)?\n([\s\S]*?)```|`([^`]+)`/g,
    (_match, lang: string | undefined, block: string | undefined, span: string | undefined) => {
      const langClass = lang ? ` class="language-${lang}"` : "";
      const slot = codeBlocks.length;
      if (block !== undefined) {
        codeBlocks.push(`<pre><code${langClass}>${block.trim()}</code></pre>`);
        return `<pre-slot-${slot}>`;
      }
      codeBlocks.push(`<code>${span}</code>`);
      return `<code-slot-${slot}>`;
    });

  // Headings (# to ######).
  html = html.replace(/^######\s+(.+)$/gm, "<h6>$1</h6>");
  html = html.replace(/^#####\s+(.+)$/gm, "<h5>$1</h5>");
  html = html.replace(/^####\s+(.+)$/gm, "<h4>$1</h4>");
  html = html.replace(/^###\s+(.+)$/gm, "<h3>$1</h3>");
  html = html.replace(/^##\s+(.+)$/gm, "<h2>$1</h2>");
  html = html.replace(/^#\s+(.+)$/gm, "<h1>$1</h1>");

  // Horizontal rule.
  html = html.replace(/^---$/gm, "<hr>");
  html = html.replace(/^\*\*\*$/gm, "<hr>");

  // Blockquote.
  html = html.replace(/^&gt;\s+(.+)$/gm, "<blockquote>$1</blockquote>");

  // Hide whole link and image destinations only during emphasis parsing.
  // Literal angle brackets are already escaped, so slots cannot come from text.
  const destinations: string[] = [];
  html = html.replace(/(\[[^\]]*\]\()(https?:\/\/[^)]+)\)/g,
    (_match, label: string, address: string) => {
      const slot = destinations.length;
      destinations.push(address);
      return label + "<destination-slot-" + slot + ">)";
    });

  // Only paired delimiters outside words introduce emphasis.
  html = html.replace(/(?<![\p{L}\p{N}\p{M}_*])(\*\*|__|\*|_)(?![\s_*])(.+?)(?<!\s)\1(?![\p{L}\p{N}\p{M}_*])/gu,
    (_match, marker: string, value: string) => {
      const tag = marker.length === 2 ? "strong" : "em";
      return `<${tag}>${value}</${tag}>`;
    });

  html = html.replace(/<destination-slot-(\d+)>/g, (_, index: string) => destinations[Number(index)] ?? "");

  // With images off (ADR-008 section 6.4) an image becomes a link to its url.
  if (options.images === false) {
    html = html.replace(/!\[([^\]]*)\]\((https:\/\/[^)]+)\)/g, (_m, alt: string, url: string) => `[${alt || "image"}](${url})`);
  }

  // Images ![alt](url) — only https:// allowed.
  html = html.replace(
    /!\[([^\]]*)\]\((https:\/\/[^)]+)\)/g,
    '<img src="$2" alt="$1" loading="lazy">',
  );
  // Remove non-https image references.
  html = html.replace(/!\[([^\]]*)\]\((?!https:\/\/)[^)]+\)/g, "[$1]");

  // Links [text](url) — target=_blank, rel=noopener.
  html = html.replace(
    /\[([^\]]+)\]\((https?:\/\/[^)]+)\)/g,
    '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>',
  );

  if (options.decisionLinks) {
    // Keep list structure even when utility resets suppress native markers.
    html = html.replace(/^ {0,3}[-+*][ \t]+(.+)$/gm, "<ul><li>$1</li></ul>")
      .replace(/^ {0,3}(\d{1,9})[.)][ \t]+(.+)$/gm, '<ol start="$1"><li>$2</li></ol>')
      .replace(/<\/ul>\n<ul>/g, "")
      .replace(/<\/ol>\n<ol start="\d{1,9}">/g, "");
  } else {
    // Unordered lists (- item or * item).
    html = html.replace(/^[-*]\s+(.+)$/gm, "<li>$1</li>");
    html = html.replace(/(<li>[\s\S]*?<\/li>)/g, "<ul>$1</ul>");
    // Merge adjacent <ul> blocks.
    html = html.replace(/<\/ul>\s*<ul>/g, "");

    // Ordered lists (1. item).
    html = html.replace(/^\d+\.\s+(.+)$/gm, "<li>$1</li>");
  }

  // Paragraphs — wrap remaining text lines.
  const lines = html.split("\n");
  const result: string[] = [];
  for (const line of lines) {
    const trimmed = line.trim();
    if (
      trimmed === "" ||
      trimmed.startsWith("<h") ||
      trimmed.startsWith("<pre") ||
      trimmed.startsWith("<ul") ||
      trimmed.startsWith("<ol") ||
      trimmed.startsWith("<li") ||
      trimmed.startsWith("<blockquote") ||
      trimmed.startsWith("<hr") ||
      trimmed.startsWith("</")
    ) {
      result.push(line);
    } else {
      result.push(`<p>${line}</p>`);
    }
  }
  html = result.join("\n");

  html = html.replace(/<(?:pre|code)-slot-(\d+)>/g, (_, index: string) => codeBlocks[Number(index)] ?? "");
  // Sanitize the final HTML.
  return sanitizeHTML(html, options);
}
