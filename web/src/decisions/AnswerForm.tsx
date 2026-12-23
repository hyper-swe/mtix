/** Compare the asker's options before answering (MTIX-219.20). */
import { type KeyboardEvent, useEffect, useLayoutEffect, useId, useRef, useState, type ReactNode } from "react";
import type { AnswerDraft, DecisionCard } from "./types";
import { DecisionApiError } from "./api";
import type { Review, Submission } from "./refreshQueue";
import { focusLocalAlert, restoreLocalFocus } from "./useDecisionFocus";
import { blockedReason } from "./answerRules";
import { Boundary, StoredField } from "./StoredField";
import { plainText } from "./format";

interface OptionsProps {
  card: DecisionCard;
  selected?: string;
  onSelect?: (value: string) => void;
}

export function Options({ card, selected, onSelect }: OptionsProps) {
  const uid = useId();
  return (
    <fieldset className="min-w-0 mx-4 mb-4 space-y-2" disabled={!onSelect}>
      <legend className="font-semibold mb-2"><span role="heading" aria-level={3}>Options ({card.options.length})</span></legend>
      {!card.options.length && <p>Answer in the note field.</p>}
      {card.options.map((o, i) => {
        const id = uid + "-" + i;
        return (
          <label key={o.id} className="mtix-d-option flex items-start gap-3 rounded-md border border-[var(--color-border)] p-3 min-w-0 cursor-pointer hover:bg-[var(--color-hover)] has-checked:border-[var(--color-accent)] has-checked:bg-[var(--color-accent-muted)] [&_input]:size-6 [&_input]:shrink-0">
            <input type="radio" name={uid} value={o.id} checked={selected === o.id}
              aria-labelledby={id} aria-describedby={id + "-details"} onChange={() => onSelect?.(o.id)} />
            <span>
              <strong>{i + 1}. <span id={id}><StoredField source={`option ${i + 1} from asker`} value={o.label} /></span></strong>
              <span id={id + "-details"} className="mtix-d-details block space-y-1 text-xs text-[var(--color-text-secondary)] [&>*]:block">
                {card.recommend?.option === o.id && <strong>Recommended by the asker</strong>}
                {o.consequence && <span>If chosen: <StoredField source="consequence from asker" value={o.consequence} /> (according to the asker)</span>}
                {o.input && <span>Input {o.input.required ? "required" : "optional"}: <StoredField source="input type from asker" value={o.input.type} /></span>}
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
  const freeText = card.options.length === 0;
  const [own, setOwn] = useState(Boolean(draft?.own_answer));
  const [listedNote, setListedNote] = useState(draft?.own_answer ? "" : draft?.note ?? "");
  const [words, setWords] = useState(draft?.own_answer ? draft.note : "");
  const note = own ? words : listedNote;
  const editor = useRef<HTMLTextAreaElement>(null);
  const moveToWords = useRef(false);
  useLayoutEffect(() => {
    if (own && moveToWords.current) editor.current?.focus();
    moveToWords.current = false;
  }, [own]);
  const [confirmation, setConfirmation] = useState<Review>();
  const { error, pending, unavailable, retry, uncertain } = submissionState(props);
  const body: AnswerDraft = retry && draft ? draft : freeText
    ? { note: note.trim(), opened_links: [...opened] }
    : own
    ? { own_answer: true, note: words.trim(), opened_links: [...opened] }
    : { option, input_value: input.trim() || undefined, note: listedNote.trim() || undefined, opened_links: [...opened] };
  const confirming = confirmation !== undefined;
  const stale = confirmation && (confirmation.submission !== props.submission || confirmation.retry !== retry ||
    JSON.stringify(confirmation.body) !== JSON.stringify(body));
  const sent = props.submission?.phase === "sent";
  const answered = !props.submission && viewerId && card.answers.some(answer =>
    answer.decider.id === viewerId && answer.status !== "refused" && !card.refused_answers.includes(answer.id));
  const locked = pending || uncertain || sent || Boolean(answered);
  const uid = useId();
  const advice = error instanceof DecisionApiError && error.code === "DECISIONS_UNAVAILABLE"
    ? "you cannot answer here. Copy your text and reload the page when answers are allowed again."
    : "you cannot answer here";
  const reason = answered ? "You already answered. A new answer requires the asker to refuse the previous one." :
    sent ? "Already sent. A new answer requires the asker to refuse the previous one." : retry && props.canRetry ? null : props.blocked ? "Wait for a successful refresh" : unavailable ? advice : pending ? "Sending answer" :
    blockedReason(card, { option, input, note, own }, opened, Boolean(viewerId));
  const opt = own ? undefined : card.options.find(o => o.id === option);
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
      <Options card={card} selected={own ? undefined : option} onSelect={locked ? undefined : id => {
        edit(); setOwn(false); setOption(id); setInput("");
      }} />
      {!freeText && <button type="button" className="mx-4 mb-4 aria-pressed:bg-[var(--color-accent-muted)]"
        disabled={locked} aria-pressed={own} aria-controls={uid + "-answer"}
        onClick={() => {
          edit(); setOwn(true); setOption(""); setInput("");
          if (own) editor.current?.focus();
          else moveToWords.current = true;
        }}>My own answer</button>}
      {children}
      <section className="space-y-2 [&_label]:block" aria-label="Answer">
        <h3>Answer</h3>
        {uncertain && <p role="status">Answer not confirmed. Only the same answer can be sent again.</p>}
        {error && <Refusal hasInput={Boolean(opt?.input)} hasOptions={card.options.length > 0} error={error} unavailable={unavailable} />}
        {opt?.input && <label>{opt.input.type === "text" ? "Input" : <>Input (<StoredField source="input type from asker" value={opt.input.type} />)</>}
          <input className="block w-full mt-1 p-2 bg-[var(--color-bg)] border border-[var(--color-border)] rounded-md" type={opt.input.type === "url" ? "url" : "text"} value={input} disabled={locked}
            onChange={e => { edit(); setInput(e.target.value); }} /></label>}
        <label>{own ? "My own answer · Note" : "Note"}{opt?.note_required || own || freeText ? " (required)" : " (optional)"}
          <textarea ref={editor} id={uid + "-answer"} aria-required={freeText || own || Boolean(opt?.note_required)}
            className="block w-full min-h-24 mt-1 p-2 bg-[var(--color-bg)] border border-[var(--color-border)] rounded-md"
            value={note} disabled={locked} onChange={e => { edit(); (own ? setWords : setListedNote)(e.target.value); }} /></label>
        <p className="mtix-d-meta text-xs text-[var(--color-text-secondary)]">Answering as: {viewerId ? <><StoredField source="your account ID" value={viewerId} /> (web, declared)</> : "no session"}</p>
        {confirming && !reason && !stale ? (
          <div role="group" aria-label="Confirm answer" className="mtix-d-confirm p-3 space-x-2 bg-[var(--color-accent-muted)]"
            onFocus={() => { inside.current = true; }} onBlur={() => { inside.current = false; }}>
            <p>Send &apos;{freeText ? "free text" : own ? "own answer, none of the listed options" : <StoredField source="choice from asker" value={opt?.label} />}&apos;
              {input.trim() && <> (<StoredField source="your input" value={input.trim()} />)</>} on <StoredField source="decision ID from the board" value={card.short_id} /> &apos;<StoredField source="question from asker" value={card.question} />&apos; to <StoredField source="asker ID from the board" value={card.asker.id} /> as <StoredField source="your account ID" value={viewerId} />?</p>
            {own ? <Boundary source="your answer"><blockquote className="mtix-d-quoted whitespace-pre-wrap [unicode-bidi:isolate] border-l-2 border-[var(--color-border)] pl-3" dir="auto">{plainText(note.trim())}</blockquote></Boundary>
              : note.trim() && <p className="whitespace-pre-wrap" dir="auto">Note: <StoredField source="your note" value={note.trim()} /></p>}
            <button type="button" autoFocus onClick={send}>Confirm</button>
            <button type="button" onClick={() => { restoreSend.current = true; setConfirmation(undefined); }}>Cancel</button>
          </div>
        ) : <>
          <button className="aria-disabled:bg-[var(--color-bg)] aria-[disabled=false]:bg-[var(--color-accent-muted)]" ref={sendButton} type="button" aria-disabled={Boolean(reason)} aria-describedby={reason ? uid : undefined} onClick={review}>{retry ? "Send again" : "Send answer"}</button>
          {reason && <span id={uid} className="mtix-d-why"> unavailable: {reason}</span>}
        </>}
      </section>
    </form>
  );
}
