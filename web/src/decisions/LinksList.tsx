/**
 * Links on a card (ADR-008 sections 6.5 and 9.4): a review link first with a
 * star, the ASCII host always shown, rel=noopener noreferrer. Opening a link
 * is reported so open_before_answer can unlock Send. Implements MTIX-219.20 (B3).
 */
import { StoredField } from "./StoredField";
import type { DecisionLink } from "./types";
import { displayHost, orderLinks, plainText, safeLink } from "./format";

function spokenLabel(label: string) {
  return `Start of link label from asker: ${plainText(label)} End of link label from asker.`;
}

export interface LinksListProps { links: DecisionLink[]; onOpened: (url: string) => void }

export function LinksList({ links, onOpened }: LinksListProps) {
  if (links.length === 0) return null;
  return (
    <ul className="mtix-d-links" aria-label="Links">
      {orderLinks(links).map((l) => {
        const safe = safeLink(l.url);
        const label = plainText(l.label) || (l.kind === "review" ? "Review page" : l.kind);
        const stored = plainText(l.label) || l.kind !== "review";
        const title = stored ? <StoredField source="link label from asker" value={label} /> : label;
        const star = l.kind === "review" ? "★ " : "";
        const req = l.required || l.open_before_answer ? " (required)" : "";
        if (!safe) return <li key={l.url}>{star}{title}{req} <span>(link not allowed)</span></li>;
        return (
          <li key={l.url}>
            {star}{title}{req} <span className="mtix-d-host" title={displayHost(safe.host)}>{safe.host}</span>{" "}
            <a href={safe.href} target="_blank" rel="noopener noreferrer" onClick={() => onOpened(l.url)}
               aria-label={`open ${stored ? spokenLabel(label) : label} at ${safe.host}`}>[open]</a>
          </li>
        );
      })}
    </ul>
  );
}
