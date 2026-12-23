import { useRef, useState } from "react";

import type { Fence } from "./decisionParts";
import { plainText } from "./format";

export function PasteBlock({ tag: Tag, text, fence }: { fence?: Fence; tag: "pre" | "blockquote"; text: string }) {
  const ref = useRef<HTMLSpanElement>(null);
  const [message, setMessage] = useState("");
  async function copy() {
    const node = ref.current;
    if (!node) return;
    setMessage("");
    try {
      await navigator.clipboard.writeText(node.textContent ?? "");
      setMessage("Copied");
    } catch {
      if (ref.current !== node) return;
      const selection = window.getSelection();
      if (selection) {
        const range = document.createRange();
        range.selectNodeContents(node);
        selection.removeAllRanges();
        selection.addRange(range);
      }
      setMessage(selection ? "Clipboard unavailable. Text selected; copy it manually."
        : "Clipboard unavailable. Select the text and copy it manually.");
    }
  }
  return <div className="my-2">
    <Tag dir="auto" style={{ whiteSpace: "pre-wrap" }} className="whitespace-pre-wrap break-words border border-[var(--color-border)] rounded-md p-2 bg-[var(--color-bg)] [unicode-bidi:isolate]">
      {fence && <><span>{plainText(fence.opening)}</span>{"\n"}</>}
      <span ref={ref}>{text}</span>
      {fence && <span>{plainText(fence.ending)}</span>}
    </Tag>
    {text && <div className="flex flex-wrap items-center gap-2 mt-1 text-sm">
      <button type="button" onClick={copy}>Copy</button>
      <span role="status" aria-live="polite">{message}</span>
    </div>}
  </div>;
}
