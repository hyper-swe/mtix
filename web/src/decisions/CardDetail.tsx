/**
 * Card detail: header, asker and addressee, ticket, source, links, context
 * (images-off SafeMarkdown), conflicted panel, answer form, timeline and
 * the acknowledgement actions (ADR-008 sections 2.2, 2.3, 6.4, 9.4).
 * Question, labels, ids, source and refusal text render as plain text only.
 * Implements MTIX-219.20 (B3).
 */
import { Fragment, Component, createRef, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { decisionPath, validDecisionId } from "./address";
import { focusLocalAlert, lostFocus } from "./useDecisionFocus";
import { splitContext } from "./splitContext";
import { SafeMarkdown } from "../components/SafeMarkdown";
import { decisionParts } from "./decisionParts";
import { PasteBlock } from "./PasteBlocks";
import type { DecisionsClient } from "./api";
import { AnswerForm, Options, type AnswerFormProps } from "./AnswerForm";
import { answerLabel, answerStatusLabel } from "./answerRules";
import { Boundary, fieldClass, StoredField } from "./StoredField";
import { overdueBy, plainText } from "./format";
import { DecisionTime } from "./DecisionTime";
import { DecisionNotices, DecisionStatus } from "./DecisionStatus";
import { NodeID } from "../components/NodeID";
import { LinksList } from "./LinksList";
import type { DecisionAnswer, DecisionCard } from "./types";

function answerLine(a: DecisionAnswer, now?: string) {
  return <>{a.answer_form === "option" && plainText(a.option).trim() ? <StoredField source="choice ID from respondent" value={answerLabel(a)} /> : answerLabel(a)} by <StoredField source="respondent ID from the board" value={a.decider.id} /> · {plainText(a.decider.kind)} · {plainText(a.channel)}
    {a.at && <> · <DecisionTime value={a.at} now={now} /></>} (declared)</>;
}

export function AnswerDetails({ answer }: { answer: DecisionAnswer }) {
  const note = plainText(answer.note);
  const input = plainText(answer.input_value);
  const literal = answer.answer_form !== "option" && answer.answer_form !== "free_text";
  const box = "mtix-d-answer-detail border border-[var(--color-border)] bg-[var(--color-bg)] rounded-md p-2 my-1 [unicode-bidi:isolate]";
  return <>
    {note.trim() && <div><strong>Note:</strong>
      <Boundary source="note from respondent">{literal ? <blockquote dir="auto" className={box + " whitespace-pre-wrap"}>{answer.answer_form === "own"
          ? decisionParts(note, "literal").map(({ kind, text, fence }, i) => kind === "pre"
            ? <PasteBlock fence={fence} key={i + ":" + text} tag="pre" text={text.replace(/\n+$/, "")} />
            : text)
          : note}</blockquote>
        : <DecisionMarkdown className={box} content={answer.note} />}</Boundary>
    </div>}
    {input.trim() && <div><strong>Input value:</strong><Boundary source="input from respondent"><div dir="auto" className="mtix-d-answer-detail border border-[var(--color-border)] bg-[var(--color-bg)] rounded-md p-2 my-1 [unicode-bidi:isolate] whitespace-pre-wrap">{input}</div></Boundary></div>}
  </>;
}

export function ConflictPanel({ card }: { card: DecisionCard }) {
  const rows = card.answers.filter((a) => a.status === "conflicting" || a.status === "agreeing" || a.status === "pinned");
  return (
    <section className="mtix-d-conflict bg-[var(--color-status-blocked-bg)]" aria-label="Conflicting answers">
      <h3>CONFLICTED: {rows.length} valid answers, no outcome yet</h3>
      <ul>{rows.map((a) => <li key={a.id}>{answerLine(a, card.now)}<AnswerDetails answer={a} /></li>)}</ul>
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
          const status = answerStatusLabel(card, a);
          return (
            <li key={t.event_id}>
              {plainText(t.kind)} by <StoredField source="event author from the board" value={t.author} />{t.at && t.at !== a?.at && <> <DecisionTime value={t.at} now={card.now} /></>}
              {a ? <> {"—"} {answerLine(a, card.now)}{status ? ` [${status}]` : ""}</> : null}
              {a && <AnswerDetails answer={a} />}
            </li>
          );
        })}
      </ol>
      {card.outcome && (
        <p className="mtix-d-quoted">Outcome: <StoredField source="result from asker" value={card.outcome.result} /> for <StoredField source="answer ID from asker" value={card.outcome.answer} />
          {card.outcome.receipt && <> — receipt (declared by the asker): <StoredField source="receipt from asker" value={JSON.stringify(card.outcome.receipt)} /></>}
          {card.outcome.refusal && <> — refused: <StoredField source="refusal from asker" value={card.outcome.refusal.text} /> <StoredField source="refusal code from asker" value={card.outcome.refusal.code} /></>}</p>
      )}
      {card.withdrawn && <p className="mtix-d-quoted">Withdrawn: <StoredField source="withdrawal code from asker" value={card.withdrawn.reason_code} /> <StoredField source="withdrawal reason from asker" value={card.withdrawn.reason} /></p>}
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
  linkable?: boolean;
  onBack?: () => void;
}

function Facts({ card, askerId }: { card: DecisionCard; askerId: string }) {
  const late = overdueBy(card.deadline, card.now);
  return (
    <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 px-4 pb-3 text-xs [&_dt]:text-[var(--color-text-secondary)]">
      <dt>Status</dt><dd><DecisionStatus card={card} /></dd>
      <dt>Asked by</dt><dd id={askerId}><span className="mtix-d-sr sr-only">Asked by </span><StoredField source="asker ID from the board" value={card.asker.id} /> ({plainText(card.asker.kind)}, declared)</dd>
      <dt>Asked</dt><dd>{card.raised_at
        ? <DecisionTime value={card.raised_at} now={card.now} />
        : "Unknown"}</dd>
      <dt>Answer by</dt><dd>{plainText(card.to) ? <StoredField source="addressee from asker" value={card.to} /> : "Not specified"}
        {card.answerable_by && ` (answerable by: ${plainText(card.answerable_by)})`}</dd>
      <dt>Ticket</dt><dd>{card.node_id ? <NodeID id={plainText(card.node_id)} className="font-mono" /> : "None"}</dd>
      <dt>Deadline</dt><dd>{card.deadline
        ? <DecisionTime value={card.deadline} now={card.now} /> : "None"}
        {late && <strong> OVERDUE by {late}</strong>}</dd>
      {Object.keys(card.source).length > 0 && <><dt>Source</dt>
        <dd>{Object.entries(card.source).map(([k, v], i) => <Fragment key={k}>
          {i > 0 && " · "}<StoredField source="source key from asker" value={k} />=<StoredField source="source value from asker" value={v} />
        </Fragment>)}</dd></>}
      {card.category && <><dt>Category</dt><dd><StoredField source="category from asker" value={card.category} /></dd></>}
    </dl>
  );
}

function DecisionContext({ text }: { text: string }) {
  const [expanded, setExpanded] = useState(false);
  const target = useId();
  const { short, full } = splitContext(text, "render");
  const quote = "mtix-d-quoted [unicode-bidi:isolate] border-l-2 border-[var(--color-border)] pl-3";
  if (!short && !full) return <p>The asker gave no background.</p>;
  return <>
    {short ? <Boundary source="context from asker"><DecisionMarkdown className={quote} content={short} /></Boundary>
      : <p>The asker gave no short summary.</p>}
    {full ? <>
      <button className="my-2" type="button" aria-expanded={expanded} aria-controls={target}
        onClick={() => setExpanded(value => !value)}>{expanded ? "Show less context" : "Read more context"}</button>
      <div id={target} hidden={!expanded}>
        {expanded && <Boundary source="context from asker"><DecisionMarkdown className={quote} content={full} /></Boundary>}
      </div>
    </> : <p className="text-xs mt-2 text-[var(--color-text-secondary)]">The asker gave no further background.</p>}
  </>;
}

function Recommendation({ card }: { card: DecisionCard }) {
  const index = card.options.findIndex(o => o.id === card.recommend?.option);
  const choice = card.options[index];
  return (
    <section aria-label="Recommendation">
      <h3>Recommendation</h3>
      {card.recommend ? <>
        <strong>{choice ? <>{index + 1}. <StoredField source="recommended choice from asker" value={choice.label} /></> : <StoredField source="recommended choice from asker" value={card.recommend.option} />}</strong>
        {card.recommend.reason && <p>From the asker: <StoredField source="recommendation from asker" value={card.recommend.reason} /></p>}
      </> : <p>No recommendation.</p>}
    </section>
  );
}

function CopyDecisionLink({ id }: { id: string }) {
  const [result, setResult] = useState("");
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(location.origin + decisionPath(id));
      setResult("Link copied.");
    } catch {
      setResult("Could not copy the link. Copy this address: " + location.origin + decisionPath(id));
    }
  };
  return <>
    <button type="button" onClick={() => void copy()}>Copy link</button>
    <span role="status" className="text-xs">{result}</span>
  </>;
}

export function CardDetail({ linkable, card, client, postAnswer, viewerId, blocked, writable, onRefresh, submission, canRetry, onBack }: CardDetailProps) {
  const [opened, setOpened] = useState<ReadonlySet<string>>(new Set());
  const [error, setError] = useState("");
  const uid = useId();
  const summary = useRef<HTMLParagraphElement>(null);
  useEffect(() => { if (error) focusLocalAlert(summary.current); }, [error]);
  const answerable = card.state === "open" || card.state === "conflicted" || card.state === "answered";
  const sent = submission?.phase === "sent" ? submission : undefined;
  const choice = card.options.find(o => o.id === sent?.body.option);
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
      <header className="flex flex-wrap items-center gap-3 px-4 py-2.5 mb-3 border-b border-[var(--color-border)]">
        <h1 className="font-semibold">Decisions Board</h1>
        {onBack && <button type="button" onClick={onBack}>Back to list</button>}
        <p className="mtix-d-meta font-mono text-xs text-[var(--color-text-secondary)]">Decision {plainText(card.short_id)}</p>
        {linkable && validDecisionId(card.id) && <CopyDecisionLink id={card.id} />}
        {linkable && !viewerId && answerable && <p className="basis-full text-xs">Open your sign-in link in this tab to return to this decision.</p>}
      </header>
      <Facts card={card} askerId={uid + "-asker"} />
      {viewerId && <DecisionNotices card={card} />}
      <section aria-label="Question">
        <h3>Question</h3>
        <h2 className={fieldClass + " mtix-d-quoted text-lg font-medium"} dir="auto" id={uid} tabIndex={-1}
          aria-label={plainText(card.question) ? `Start of question from asker: ${plainText(card.question)} End of question from asker.` : undefined}>
          {plainText(card.question) || "(no question)"}
        </h2>
      </section>
      <section aria-label="Context">
        {card.possible_plain_reply_at && <p>Possible plain reply from the addressee at <DecisionTime value={card.possible_plain_reply_at} now={card.now} />. This does not answer the decision.</p>}
        <h3>Context</h3>
        <DecisionContext text={card.context ?? ""} />
      </section>
      {submission?.savedEvent && <p role="status">Answer saved. Refresh to see the updated card. Event: <bdi>{plainText(submission.savedEvent)}</bdi></p>}
      {answerable ? <AnswerForm blocked={blocked} writable={writable} key={viewerId} card={card} postAnswer={postAnswer} viewerId={viewerId} opened={opened}
        submission={submission} canRetry={canRetry}>{information}</AnswerForm> : <><Options card={card} />{information}</>}
      {sent?.sentAt && <p role="status" className="mtix-d-sent p-4 bg-[var(--color-status-done-bg)]">Answer sent: <strong>{sent.body.own_answer ? "Own answer, none of the listed options" : choice?.label || sent.body.option ? <StoredField source="choice from asker" value={choice?.label || sent.body.option} /> : "Free text"}</strong>
        {sent.body.input_value && <> · <StoredField source="your input" value={sent.body.input_value} /></>}
        {sent.body.note && <> · {sent.body.own_answer
          ? <StoredField source="your answer" value={sent.body.note} />
          : <StoredField source="your note" value={sent.body.note} />}</>} at <DecisionTime value={sent.sentAt} /></p>}
      {sent && !sent.answerEvent && card.state === "open" && card.answers.some(a =>
        a.status === "refused" && a.decider.id === viewerId) &&
        <p role="note" className="p-4">This card is open. Check the timeline first. If the asker refused your answer, reload the page to answer again.</p>}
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
    return <article ref={this.root} className="mtix-d-card bg-[var(--color-surface)] border-b border-[var(--color-border)]
      [&_section]:p-4 [&_section]:border-t [&_section]:border-[var(--color-border)]
      [&_h3]:font-semibold [&_h3]:mb-2 [&_li]:my-1 [&_pre]:overflow-auto [&_pre]:max-w-full
      [&_[data-card-action]]:ml-4 [&_[data-card-action]]:mb-3" aria-labelledby={uid} aria-describedby={uid + "-asker"}>
      {children}
    </article>;
  }
}

function DecisionMarkdown({ content, className }: { content: string; className: string }) {
  const blocks = decisionParts(content);
  if (blocks.every(block => block.kind === "prose")) {
    return <SafeMarkdown className={className} content={content} images={false} decisionLinks />;
  }
  return <div className={className}>{blocks.map(({ kind, text, fence }, i) =>
    kind === "prose" ? text.trim() && <SafeMarkdown key={i} content={text} images={false} decisionLinks />
      : <PasteBlock fence={fence} key={i + ":" + text} tag={kind} text={plainText(text).replace(/\n+$/, "")} />
  )}</div>;
}
