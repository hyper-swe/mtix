export type Fence = { opening: string; ending: string };

type Part = { fence?: Fence; kind: "prose" | "pre" | "blockquote"; text: string };

export function decisionParts(content: string, mode: "markdown" | "literal" = "markdown"): Part[] {
  const lines = content.replace(/\r\n?/g, "\n").split("\n");
  const result: Part[] = [];
  const marker = /^ {0,3}>[ \t]?/;
  let start = 0;
  let i = 0;
  while (i < lines.length) {
    const line = lines[i] ?? "";
    const fence = /^ {0,3}(\x60{3,}|~{3,})/.exec(line)?.[1];
    const first = i;
    let block: Part;
    if (fence) {
      i++;
      while (i < lines.length) {
        const end = /^ {0,3}(\x60+|~+)[ \t]*$/.exec(lines[i] ?? "")?.[1];
        if (end?.startsWith(fence)) break;
        i++;
      }
      if (i === lines.length) break; // Leave incomplete fences to the normal renderer.
      const inside = lines.slice(first + 1, i).join("\n");
      const text = inside.replace(/\n+$/, "");
      const ending = inside.slice(text.length) + (i > first + 1 ? "\n" : "") + lines[i];
      block = { kind: "pre", text, fence: { opening: line, ending } };
      i++;
    } else if (mode === "markdown" && marker.test(line)) {
      while (i < lines.length && marker.test(lines[i] ?? "")) i++;
      block = { kind: "blockquote", text: lines.slice(first, i).map(s => s.replace(marker, "")).join("\n") };
    } else {
      i++;
      continue;
    }
    if (first > start) result.push({ kind: "prose", text: lines.slice(start, first).join("\n") });
    result.push(block);
    start = i;
  }
  if (start < lines.length) result.push({ kind: "prose", text: lines.slice(start).join("\n") });
  return result;
}
