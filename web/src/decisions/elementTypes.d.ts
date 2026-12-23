/** JSX typing for the <mtix-decisions-v1> element (ADR-008 section 9.3, MTIX-219.20). */
import type { DetailedHTMLProps, HTMLAttributes } from "react";

type DecisionsElementProps = DetailedHTMLProps<HTMLAttributes<HTMLElement>, HTMLElement> & {
  "api-base"?: string;
  "filter-to"?: string;
  "filter-key-prefix"?: string;
  mode?: "list" | "card";
  "decision-id"?: string;
  transport?: "events" | "poll";
  "poll-interval"?: string;
};

declare module "react" {
  namespace JSX {
    interface IntrinsicElements {
      "mtix-decisions-v1": DecisionsElementProps;
    }
  }
}
