// Keep these line checks in sync with SplitDecisionContext in the server.
const blockStart = /^ *(?:[#>|<]|\x60{3}|~~~|[-+*] |[0-9]+[.)] |\[[^\]]+\]:)/;
const ruleLine = /^[-=*_|: ]+$/;
const indented = /^(?: {4}| *\t)/;
const blank = /^[ \t]*$/;

// Only ASCII space, tab and normalized newline are padding, not NBSP.
function trimEnd(text: string) {
  let end = text.length;
  while (end && " \t\n".includes(text.charAt(end - 1))) end--;
  return text.slice(0, end);
}

export function splitContext(text: string, mode: "canonical" | "render" = "canonical") {
  const lines = text.replace(/\r\n?/g, "\n").split("\n");
  let start = 0;
  while (start < lines.length && blank.test(lines[start] ?? "")) start++;
  let end = start;
  while (end < lines.length && !blank.test(lines[end] ?? "")) end++;
  const paragraph = lines.slice(start, end);
  const short = trimEnd(paragraph.join("\n").replace(/^[ \t\n]+/, ""));
  if (Array.from(short).length > 600 ||
      paragraph.some(line => blockStart.test(line) || ruleLine.test(line) || indented.test(line))) {
    return { short: "", full: background(start) };
  }
  while (end < lines.length && blank.test(lines[end] ?? "")) end++;
  return { short, full: background(end) };

  function background(from: number) {
    const source = lines.slice(from).join("\n");
    // A final quote can end in literal spaces or tabs. Let the block parser
    // see them before any presentation or clipboard operation.
    return mode === "render" ? source : trimEnd(source);
  }
}
