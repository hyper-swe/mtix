/**
 * Wire types for the mtix.decision/1 card and the list envelope
 * (ADR-008 sections 9.2 and 14.1). Consumers ignore unknown fields (9.1).
 * Implements MTIX-219.20 (B3).
 */

export interface DecisionActor { id: string; kind: string; model?: string }

export interface DecisionInput { type: "text" | "finding_id" | "story_ref" | "url"; required: boolean }

export interface DecisionOption {
  id: string;
  label: string;
  consequence?: string;
  input?: DecisionInput;
  note_required?: boolean;
}

export interface DecisionLink {
  kind: string;
  url: string;
  label?: string;
  required?: boolean;
  open_before_answer?: boolean;
}

export type DecisionAnswerStatus = "pinned" | "agreeing" | "conflicting" | "refused";

export interface DecisionAnswer {
  id: string;
  answer_form?: "option" | "free_text" | "own";
  option: string | null;
  input_value: string | null;
  note: string;
  decider: DecisionActor;
  channel: string;
  at?: string;
  status?: DecisionAnswerStatus;
}

export type DecisionState =
  | "open" | "conflicted" | "answered" | "applied" | "withdrawn" | "superseded" | "invalid";

export interface DecisionTimelineEntry { event_id: string; kind: string; author: string; at?: string }

export interface DecisionCard {
  closed_at?: string | null;
  schema: string;
  id: string;
  short_id: string;
  state: DecisionState;
  flags: string[];
  view_flags?: string[];
  node_id: string;
  asker: DecisionActor;
  to: string;
  answerers: string[];
  answerable_by?: string;
  possible_plain_reply_at?: string;
  question?: string;
  context: string;
  options: DecisionOption[];
  recommend: { option: string; reason?: string } | null;
  links: DecisionLink[];
  missing_required_links: string[];
  deadline?: string;
  key?: string;
  category?: string;
  source: Record<string, string>;
  requires_outcome?: boolean;
  raised_at: string | null;
  effective_answer: DecisionAnswer | null;
  agreeing_answers: string[];
  conflicting_answers: string[];
  refused_answers: string[];
  answers: DecisionAnswer[];
  outcome: { answer: string; result: string; receipt?: Record<string, unknown>; refusal?: { code?: string; text?: string } } | null;
  withdrawn: { reason_code?: string; reason?: string } | null;
  superseded_by: string[];
  invalid_reason: string | null;
  now?: string;
  timeline: DecisionTimelineEntry[];
}

export interface LegacyDecision { event_id?: string; to?: string; node_id: string; author: string; at: string; text: string; reply_hint: string }

export interface DecisionList {
  view?: string;
  awaiting_outcome?: number;
  unknown_time_left_out?: number;
  items: DecisionCard[];
  next_cursor: string;
  now?: string;
  synced_at?: string;
  viewer?: { id: string; kind: string; channel: string };
  legacy: LegacyDecision[];
}

export type AnswerDraft = { opened_links?: string[] } & (
  | { own_answer?: true; note: string; option?: never; input_value?: never }
  | { option: string; input_value?: string; note?: string; own_answer?: never }
);

export type AnswerBody = AnswerDraft & {
  request_key: string;
};

export type AnswerResult = DecisionCard | { id: string; event_id: string; state: string; idempotent: boolean };
