/**
 * SafeMarkdown — XSS-safe markdown rendering per NFR-5.1.
 * Renders markdown to HTML with strict sanitization.
 * Strips: script, event handlers, javascript: URLs, data: URLs.
 * Allows: headings, paragraphs, lists, code blocks, links, bold, italic,
 * blockquote, hr, images (only https:// URLs).
 * Per MTIX-9.5.2.
 */

import { useMemo } from "react";
import { markdownToHTML } from "./safeMarkdown.utils";

export interface SafeMarkdownProps {
  /** Markdown text to render. */
  content: string;
  /** Additional CSS class. */
  className?: string;
  /** Render images as links when false (ADR-008 section 6.4). Default true. */
  images?: boolean;
  decisionLinks?: boolean;
}

function MarkdownBlock({ content, className = "", images = true, decisionLinks = false }: SafeMarkdownProps) {
  const html = useMemo(() => markdownToHTML(content, { images, decisionLinks }), [content, images, decisionLinks]);

  return (
    <div
      className={`prose prose-sm max-w-none ${decisionLinks
        ? "space-y-2 [&_ul]:list-disc [&_ol]:list-decimal [&_ul]:pl-6 [&_ol]:pl-6"
        : ""} ${className}`}
      data-testid="safe-markdown"
      dangerouslySetInnerHTML={{ __html: html }}
    />
  );
}

function cells(line: string) {
  return line.trim().replace(/^\||\|$/g, "").split(/(?<!\\)\|/).map(cell => cell.trim().replace(/\\\|/g, "|"));
}

// Split only complete tables, before parsing inline markup. Every cell still
// goes through the same sanitization and link policy as surrounding prose.
function tableBlocks(content: string) {
  const lines = content.split(/\r?\n/);
  const blocks: (string | string[][])[] = [];
  let start = 0, fenced = false;
  for (let i = 0; i + 1 < lines.length; i++) {
    const line = lines[i] ?? "";
    const next = lines[i + 1] ?? "";
    if (line.trimStart().startsWith("```")) fenced = !fenced;
    if (fenced || !line.includes("|") || !next.includes("|")) continue;
    const headings = cells(line);
    const rule = cells(next);
    if (rule.length !== headings.length || !rule.every(cell => /^:?-+:?$/.test(cell))) continue;
    if (i > start) blocks.push(lines.slice(start, i).join("\n"));
    const rows = [headings];
    i++;
    while (lines[i + 1]?.includes("|")) {
      const row = cells(lines[i + 1] ?? "");
      if (row.length !== headings.length) break;
      rows.push(row);
      i++;
    }
    blocks.push(rows);
    start = i + 1;
  }
  if (start < lines.length) blocks.push(lines.slice(start).join("\n"));
  return blocks;
}

export function SafeMarkdown(props: SafeMarkdownProps) {
  const { content, decisionLinks, className } = props;
  const blocks = useMemo(() => decisionLinks && content.includes("|") ? tableBlocks(content) : [content], [content, decisionLinks]);
  if (blocks.length === 1 && typeof blocks[0] === "string") return <MarkdownBlock {...props} />;
  const cell = (text: string) => <MarkdownBlock {...props} className="" content={text} />;
  return <div className={`space-y-3 ${className ?? ""}`}>{blocks.map((block, i) => typeof block === "string"
    ? <MarkdownBlock key={i} {...props} className="" content={block} />
    : <div key={i} className="mtix-d-table overflow-x-auto max-w-full [&_table]:w-full [&_th]:bg-[var(--color-bg)] [&_th]:text-left [&_th]:p-2 [&_td]:p-2 [&_td]:border-t [&_td]:border-[var(--color-border)]" tabIndex={0} role="region" aria-label="Scrollable table">
      <table>
        <thead><tr>{block[0]?.map((text, j) => <th key={j} scope="col">{cell(text)}</th>)}</tr></thead>
        <tbody>{block.slice(1).map((row, n) => <tr key={n}>{row.map((text, j) => <td key={j}>{cell(text)}</td>)}</tr>)}</tbody>
      </table>
    </div>)}</div>;
}
