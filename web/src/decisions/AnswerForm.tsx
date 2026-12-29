/** Compare the asker's options before answering (MTIX-219.20). */
import { type KeyboardEvent, useEffect, useLayoutEffect, useId, useRef, useState, type ReactNode } from "react";
import type { DecisionCard } from "./types";
import { DecisionApiError } from "./api";
import type { Review, Submission } from "./refreshQueue";
import { focusLocalAlert, restoreLocalFocus } from "./useDecisionFocus";
import { blockedReason } from "./answerRules";
import { plainText } from "./format";

interface OptionsProps {
  card: DecisionCard;
  selected?: string;
  onSelect?: (value: string) => void;
}

export function Options({ card, selected, onSelect }: OptionsProps) {
  const uid = useId();
  return (
    <fieldset disabled={!onSelect}>
      <legend><span role="heading" aria-level={3}>Options ({card.options.length})</span></legend>
      {!card.options.length && <p>Answer in the note field.</p>}
      {card.options.map((o, i) => {
        const id = uid + "-" + i;
        return (
          <label key={o.id} className="mtix-d-option">
            <input type="radio" name={uid} value={o.id} checked={selected === o.id}
              aria-labelledby={id} aria-describedby={id + "-details"} onChange={() => onSelect?.(o.id)} />
            <span>
              <strong>{i + 1}. <span id={id}>{plainText(o.label)}</span></strong>
              <span id={id + "-details"} className="mtix-d-details">
                {card.recommend?.option === o.id && <strong>Recommended by the asker</strong>}
                {o.consequence && <span>If chosen: {plainText(o.consequence)} (according to the asker)</span>}
                {o.input && <span>Input {o.input.required ? "required" : "optional"}: {plainText(o.input.type)}</span>}
                {o.note_required && <span>Note required</span>}
              </span>
            </span>
          </label>
        );
      })}
    </fieldset>
  );
}

export interface AnswerFormProps {
  card: DecisionCard;
  postAnswer: (review: Review) => void;
  viewerId: string | undefined;
  blocked: boolean;
  writable: () => boolean;
  opened: ReadonlySet<string>;
  submission?: Submission;
  canRetry: boolean;
  children: ReactNode;
}

function submissionState({ submission }: AnswerFormProps) {
  const error = submission?.error;
  const pending = submission?.phase === "pending";
  const retry = submission?.phase === "retry";
  const uncertain = retry || submission?.phase === "uncertain";
  const unavailable = submission?.phase === "refused" && error instanceof DecisionApiError &&
    (error.code === "SESSION_REQUIRED" || error.code === "DECISIONS_UNAVAILABLE");
  return { error, pending, unavailable, retry, uncertain };
}

function Refusal({ error, unavailable, hasInput, hasOptions }: { error: Error; unavailable: boolean; hasInput: boolean; hasOptions: boolean }) {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => { focusLocalAlert(ref.current); }, [error]);
  const go = (selector: string, fallback = selector) => {
    const form = ref.current?.closest("form");
    (form?.querySelector<HTMLElement>(selector) ?? form?.querySelector<HTMLElement>(fallback))?.focus();
  };
  return (
    <div role="alert" tabIndex={-1} ref={ref} className="mtix-d-error" data-testid="answer-error">
      {unavailable && <p>You cannot answer here.</p>}
      <strong>{error instanceof DecisionApiError ? plainText(error.code) : "ERROR"}</strong>: {plainText(error.message)}
      {error instanceof DecisionApiError && error.fix ? <> Fix: {plainText(error.fix)}</> : null}
      {!unavailable && <div>
        {hasOptions && <button type="button" onClick={() => go("input[type=radio]:checked", "input[type=radio]")}>Go to options</button>}
        {hasInput && <button type="button" onClick={() => go("input:not([type=radio])")}>Go to input</button>}
        <button type="button" onClick={() => go("textarea")}>Go to note</button>
      </div>}
    </div>
  );
}

function isEditor(target: EventTarget | null) {
  return target instanceof HTMLElement && target.matches("textarea, input:not([type=radio])");
}

function localKey(e: Pick<globalThis.KeyboardEvent, "ctrlKey" | "metaKey" | "altKey" | "key" | "isComposing">) {
  return e.isComposing || !(e.ctrlKey || e.metaKey || e.altKey) ||
    (e.key === "Enter" && (e.ctrlKey || e.metaKey));
}

function useReviewKeys(review: () => void, confirming: boolean) {
  const sendButton = useRef<HTMLButtonElement>(null);
  const form = useRef<HTMLFormElement>(null);
  useEffect(() => {
    // React filters non-printing keypresses before invoking JSX handlers.
    const node = form.current;
    const contain = (event: Event) => {
      if (event instanceof window.KeyboardEvent && localKey(event) &&
        (isEditor(event.target) || event.key === "Enter")) event.stopPropagation();
    };
    node?.addEventListener("keypress", contain);
    return () => node?.removeEventListener("keypress", contain);
  }, []);
  const onKeyDown = (e: KeyboardEvent<HTMLFormElement>) => {
    if (!localKey(e.nativeEvent)) return;
    const command = (e.ctrlKey || e.metaKey) && e.key === "Enter";
    if (isEditor(e.target) || command) e.stopPropagation();
    if (e.nativeEvent.isComposing || (e.key !== "Enter" && e.key !== " ")) return;
    if (confirming) {
      if (e.repeat || command) e.preventDefault();
    } else if (e.target === sendButton.current || command) {
      e.preventDefault();
      if (!e.repeat) review();
    }
  };
  const onKeyUp = (e: KeyboardEvent<HTMLFormElement>) => {
    if (localKey(e.nativeEvent) && (isEditor(e.target) || e.key === "Enter")) e.stopPropagation();
  };
  return { sendButton, form, onKeyDown, onKeyUp };
}

export function AnswerForm(props: AnswerFormProps) {
  const { card, viewerId, opened, children } = props;
  const draft = props.submission?.body;
  const [option, setOption] = useState(draft?.option ?? "");
  const [input, setInput] = useState(draft?.input_value ?? "");
  const [note, setNote] = useState(draft?.note ?? "");
  const [confirmation, setConfirmation] = useState<Review>();
  const { error, pending, unavailable, retry, uncertain } = submissionState(props);
  const body = retry && draft ? draft : { option, input_value: input.trim() || undefined,
    note: note.trim() || undefined, opened_links: [...opened] };
  const confirming = confirmation !== undefined;
  const stale = confirmation && (confirmation.submission !== props.submission || confirmation.retry !== retry ||
    JSON.stringify(confirmation.body) !== JSON.stringify(body));
  const locked = pending || uncertain;
  const uid = useId();
  const advice = error instanceof DecisionApiError && error.code === "DECISIONS_UNAVAILABLE"
    ? "you cannot answer here. Copy your text and reload the page when answers are allowed again."
    : "you cannot answer here";
  const reason = retry && props.canRetry ? null : props.blocked ? "Wait for a successful refresh" : unavailable ? advice : pending ? "Sending answer" :
    blockedReason(card, { option, input, note }, opened, Boolean(viewerId));
  const opt = card.options.find(o => o.id === option);
  const review = () => { if (!reason) setConfirmation({ submission: props.submission, retry, body }); };
  const { sendButton, form, onKeyDown, onKeyUp } = useReviewKeys(review, confirming);
  const restoreSend = useRef(false);
  useLayoutEffect(() => {
    if (restoreSend.current && !confirming) {
      restoreSend.current = false;
      restoreLocalFocus(sendButton.current);
    }
  }, [confirming, sendButton]);
  const send = () => {
    if (!confirmation || stale || reason || pending || !(retry ? props.canRetry : props.writable())) return;
    setConfirmation(undefined);
    restoreSend.current = inside.current;
    props.postAnswer(confirmation);
  };
  const edit = () => setConfirmation(undefined);
  const inside = useRef(false);
  useLayoutEffect(() => {
    if (confirming && (reason || stale)) {
      setConfirmation(undefined);
      if (inside.current) restoreLocalFocus(sendButton.current);
    }
    if (!confirming || reason || stale) inside.current = false;
  }, [confirming, reason, stale, sendButton]);
  return (
    <form className="mtix-d-answer" onSubmit={e => e.preventDefault()} aria-label="Answer"
      ref={form} onKeyDown={onKeyDown} onKeyUp={onKeyUp}>
      <Options card={card} selected={option} onSelect={locked ? undefined : id => { edit(); setOption(id); setInput(""); }} />
      {children}
      <section aria-label="Answer">
        <h3>Answer</h3>
        {uncertain && <p role="status">Answer not confirmed. Only the same answer can be sent again.</p>}
        {error && <Refusal hasInput={Boolean(opt?.input)} hasOptions={card.options.length > 0} error={error} unavailable={unavailable} />}
        {opt?.input && <label>{opt.input.type === "text" ? "Input" : `Input (${opt.input.type})`}
          <input type={opt.input.type === "url" ? "url" : "text"} value={input} disabled={locked}
            onChange={e => { edit(); setInput(e.target.value); }} /></label>}
        <label>Note{opt?.note_required || !card.options.length ? " (required)" : " (optional)"}
          <textarea value={note} disabled={locked} onChange={e => { edit(); setNote(e.target.value); }} /></label>
        <p className="mtix-d-meta">Answering as: {viewerId ? `${plainText(viewerId)} (web, declared)` : "no session"}</p>
        {confirming && !reason && !stale ? (
          <div role="group" aria-label="Confirm answer" className="mtix-d-confirm"
            onFocus={() => { inside.current = true; }} onBlur={() => { inside.current = false; }}>
            <p>Send &apos;{plainText(opt?.label ?? "note")}&apos;{input.trim() ? ` (${plainText(input.trim())})` : ""} on {plainText(card.short_id)} &apos;{plainText(card.question)}&apos; to {plainText(card.asker.id)} as {plainText(viewerId)}?</p>
            {note.trim() && <p>Note: {plainText(note.trim())}</p>}
            <button type="button" autoFocus onClick={send}>Confirm</button>
            <button type="button" onClick={() => { restoreSend.current = true; setConfirmation(undefined); }}>Cancel</button>
          </div>
        ) : <>
          <button ref={sendButton} type="button" aria-disabled={Boolean(reason)} aria-describedby={reason ? uid : undefined} onClick={review}>{retry ? "Send again" : "Send answer"}</button>
          {reason && <span id={uid} className="mtix-d-why"> unavailable: {reason}</span>}
        </>}
      </section>
    </form>
  );
}
