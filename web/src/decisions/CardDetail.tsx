/**
 * Card detail: header, asker and addressee, ticket, source, links, context
 * (images-off SafeMarkdown), conflicted panel, answer form, timeline and
 * the acknowledgement actions (ADR-008 sections 2.2, 2.3, 6.4, 9.4).
 * Question, labels, ids, source and refusal text render as plain text only.
 * Implements MTIX-219.20 (B3).
 */
import { Component, createRef, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { focusLocalAlert, lostFocus } from "./useDecisionFocus";
import { SafeMarkdown } from "../components/SafeMarkdown";
import type { DecisionsClient } from "./api";
import { AnswerForm, Options, type AnswerFormProps } from "./AnswerForm";
import { formatAge, overdueBy, plainText } from "./format";
import { stateWord } from "./grouping";
import { LinksList } from "./LinksList";
import type { DecisionAnswer, DecisionCard } from "./types";

function answerLine(a: DecisionAnswer): string {
  return `${plainText(a.option) || "(free text)"} by ${plainText(a.decider.id)} · ${plainText(a.decider.kind)} · ${plainText(a.channel)}${a.at ? ` · ${a.at}` : ""} (declared)`;
}

function AnswerDetails({ answer }: { answer: DecisionAnswer }) {
  const note = plainText(answer.note);
  const input = plainText(answer.input_value);
  return <>
    {note.trim() && <div><strong>Note:</strong>
      <SafeMarkdown className="mtix-d-answer-detail" content={answer.note} images={false} decisionLinks />
    </div>}
    {input.trim() && <div><strong>Input value:</strong><div dir="auto" className="mtix-d-answer-detail">{input}</div></div>}
  </>;
}

export function ConflictPanel({ card }: { card: DecisionCard }) {
  const rows = card.answers.filter((a) => a.status === "conflicting" || a.status === "agreeing" || a.status === "pinned");
  return (
    <section className="mtix-d-conflict" aria-label="Conflicting answers">
      <h3>CONFLICTED: {rows.length} valid answers, no outcome yet</h3>
      <ul>{rows.map((a) => <li key={a.id}>{answerLine(a)}<AnswerDetails answer={a} /></li>)}</ul>
      <p>The asker must not act until this is resolved. To resolve: the asker writes an outcome naming one answer, or refuses all and re-asks.
        Answers agree only when option, input and note are all equal.</p>
    </section>
  );
}

export function Timeline({ card }: { card: DecisionCard }) {
  const byId = new Map(card.answers.map((a) => [a.id, a]));
  return (
    <section aria-label="Timeline">
      <h3>Timeline</h3>
      <ol>
        {card.timeline.map((t) => {
          const a = byId.get(t.event_id);
          return (
            <li key={t.event_id}>
              {plainText(t.kind)} by {plainText(t.author)}{t.at ? <> <time aria-label={t.at} dateTime={t.at}>{t.at}</time></> : null}
              {a ? <> {"—"} {answerLine(a)}{a.status ? ` [${a.status}]` : ""}</> : null}
              {a && <AnswerDetails answer={a} />}
            </li>
          );
        })}
      </ol>
      {card.outcome && (
        <p className="mtix-d-quoted">Outcome: {plainText(card.outcome.result)} for {plainText(card.outcome.answer)}
          {card.outcome.receipt ? ` — receipt (declared by the asker): ${plainText(JSON.stringify(card.outcome.receipt))}` : ""}
          {card.outcome.refusal ? ` — refused: ${plainText(card.outcome.refusal.text)} ${plainText(card.outcome.refusal.code)}` : ""}</p>
      )}
      {card.withdrawn && <p className="mtix-d-quoted">Withdrawn: {plainText(card.withdrawn.reason_code)} {plainText(card.withdrawn.reason)}</p>}
    </section>
  );
}

export interface CardDetailProps {
  card: DecisionCard;
  client: DecisionsClient;
  postAnswer: AnswerFormProps["postAnswer"];
  viewerId: string | undefined;
  blocked: boolean;
  writable: () => boolean;
  onRefresh: (at: number) => void;
  submission: AnswerFormProps["submission"];
  canRetry: boolean;
  onBack?: () => void;
}

function Facts({ card, askerId }: { card: DecisionCard; askerId: string }) {
  const late = overdueBy(card.deadline, card.now);
  const age = formatAge(card.raised_at, card.now);
  return (
    <dl>
      <dt>Status</dt><dd><strong>{stateWord(card)}</strong></dd>
      <dt>Asked by</dt><dd id={askerId}><span className="mtix-d-sr">Asked by </span>{plainText(card.asker.id)} ({plainText(card.asker.kind)}, declared)</dd>
      <dt>Asked</dt><dd>{card.raised_at
        ? <time dateTime={card.raised_at} aria-label={card.raised_at}>{card.raised_at}{age && ` (${age} ago)`}</time>
        : "Unknown"}</dd>
      <dt>Answer by</dt><dd>{plainText(card.to) || "Not specified"}
        {card.answerable_by && ` (answerable by: ${plainText(card.answerable_by)})`}</dd>
      <dt>Ticket</dt><dd>{plainText(card.node_id) || "None"}</dd>
      <dt>Deadline</dt><dd>{card.deadline
        ? <time dateTime={card.deadline} aria-label={card.deadline}>{card.deadline}</time> : "None"}
        {late && <strong> OVERDUE by {late}</strong>}</dd>
      {Object.keys(card.source).length > 0 && <><dt>Source</dt>
        <dd>{Object.entries(card.source).map(([k, v]) => `${plainText(k)}=${plainText(v)}`).join(" · ")}</dd></>}
      {card.category && <><dt>Category</dt><dd>{plainText(card.category)}</dd></>}
    </dl>
  );
}

function Recommendation({ card }: { card: DecisionCard }) {
  const index = card.options.findIndex(o => o.id === card.recommend?.option);
  const choice = card.options[index];
  return (
    <section aria-label="Recommendation">
      <h3>Recommendation</h3>
      {card.recommend ? <>
        <strong>{choice ? `${index + 1}. ${plainText(choice.label)}` : plainText(card.recommend.option)}</strong>
        {card.recommend.reason && <p>From the asker: {plainText(card.recommend.reason)}</p>}
      </> : <p>No recommendation.</p>}
    </section>
  );
}

export function CardDetail({ card, client, postAnswer, viewerId, blocked, writable, onRefresh, submission, canRetry, onBack }: CardDetailProps) {
  const [opened, setOpened] = useState<ReadonlySet<string>>(new Set());
  const [error, setError] = useState("");
  const uid = useId();
  const summary = useRef<HTMLParagraphElement>(null);
  useEffect(() => { if (error) focusLocalAlert(summary.current); }, [error]);
  const answerable = card.state === "open" || card.state === "conflicted" || card.state === "answered";
  const ack = (f: () => Promise<void>) => () => {
    if (blocked || !writable()) return;
    setError("");
    const at = Date.now();
    void f().then(() => onRefresh(at), e => setError(plainText(e instanceof Error ? e.message : String(e))));
  };
  const information = <>
    <section aria-label="Links">
      <h3>Links</h3>
      {card.missing_required_links.length > 0 && <p role="note">Missing required review link.</p>}
      {card.links.length ? <LinksList links={card.links} onOpened={u => setOpened(s => new Set(s).add(u))} /> : "No links."}
    </section>
    <Recommendation card={card} />
    {card.state === "conflicted" && <ConflictPanel card={card} />}
  </>;
  return (
    <FocusCard uid={uid}>
      {onBack && <button type="button" onClick={onBack}>Back to list</button>}
      <p className="mtix-d-meta">Decision {plainText(card.short_id)}</p>
      <Facts card={card} askerId={uid + "-asker"} />
      <section aria-label="Question">
        <h3>Question</h3>
        <h2 className="mtix-d-quoted" id={uid} tabIndex={-1}>{plainText(card.question) || "(no question)"}</h2>
      </section>
      <section aria-label="Context">
        <h3>Context</h3>
        {card.context ? <SafeMarkdown className="mtix-d-quoted" content={card.context} images={false} decisionLinks /> : "No context provided."}
      </section>
      {answerable ? <AnswerForm blocked={blocked} writable={writable} key={viewerId} card={card} postAnswer={postAnswer} viewerId={viewerId} opened={opened}
        submission={submission} canRetry={canRetry}>{information}</AnswerForm> : <><Options card={card} />{information}</>}
      {error && <p role="alert" tabIndex={-1} ref={summary}>{error}</p>}
      {viewerId && card.view_flags?.includes("closed_without_your_answer") && <button data-card-action="1" type="button" aria-disabled={blocked} onClick={ack(() => client.ackClosed(card.id))}>Acknowledge</button>}
      {viewerId && card.view_flags?.includes("needs_attention") && <button data-card-action="2" type="button" aria-disabled={blocked} onClick={ack(() => client.ackAttention(card.id))}>Acknowledge attention</button>}
      {viewerId && !card.view_flags?.includes("set_aside") && answerable && <button data-card-action="3" type="button" aria-disabled={blocked} onClick={ack(() => client.setAside(card.id))}>Set aside</button>}
      <Timeline card={card} />
    </FocusCard>
  );
}

interface FocusProps { uid: string; children: ReactNode }

// Read the actual focus immediately before React changes the DOM. Focus events
// outside a shadow root cannot distinguish moves between its descendants.
class FocusCard extends Component<FocusProps> {
  private readonly root = createRef<HTMLElement>();

  override getSnapshotBeforeUpdate() {
    const area = this.root.current;
    const active = (area?.getRootNode() as Document | ShadowRoot | undefined)?.activeElement;
    return active instanceof HTMLElement && area?.contains(active) ? active : null;
  }

  override componentDidUpdate(_props: FocusProps, _state: unknown, last?: HTMLElement | null) {
    const area = this.root.current;
    if (!area || !last || last.isConnected || !lostFocus(area)) return;
    const actions = Array.from(area.querySelectorAll<HTMLButtonElement>("button[data-card-action]:enabled:not([aria-disabled=true])"));
    const next = actions.find(button => Number(button.dataset.cardAction) > Number(last.dataset.cardAction ?? 0));
    (next ?? actions[0] ?? area.querySelector<HTMLElement>("h2[tabindex]"))?.focus();
  }

  override render() {
    const { uid, children } = this.props;
    return <article ref={this.root} className="mtix-d-card" aria-labelledby={uid} aria-describedby={uid + "-asker"}>
      {children}
    </article>;
  }
}
