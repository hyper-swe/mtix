import type { ReactNode } from "react";
import { plainText } from "./format";

// Keep both announcements outside the directional isolate and any copy target.
export function Boundary({ source, children }: { source: string; children: ReactNode }) {
  return <>
    <span className="mtix-d-sr sr-only">{` Start of ${source}: `}</span>
    {children}
    <span className="mtix-d-sr sr-only">{` End of ${source}. `}</span>
  </>;
}

export const fieldClass = "mtix-d-field border border-current rounded-sm px-1 box-decoration-clone whitespace-pre-wrap [overflow-wrap:anywhere] [unicode-bidi:isolate]";

export function StoredField({ source, value }: { source: string; value: string | null | undefined }) {
  const text = plainText(value);
  if (!text) return null;
  return <Boundary source={source}><bdi dir="auto" className={fieldClass}>{text}</bdi></Boundary>;
}
