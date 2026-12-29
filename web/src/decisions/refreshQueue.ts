import { DecisionApiError, type DecisionsClient, type ListParams, type ViewActivity } from "./api";
import { pageBindings, type ViewWindow } from "./pageBinding";
import { newRequestKey } from "./format";
import type { AnswerBody, DecisionCard, DecisionList } from "./types";

// D18: HubContactFastWindow in internal/service/contact_scheduler.go (10 minutes).
export const FAST_WINDOW_SECONDS = 600;

const READ_TIMEOUT_MS = 30_000;
class ReadTimeout extends Error {}

type Draft = Omit<AnswerBody, "request_key">;
export interface Submission {
  key: string;
  outstanding: number;
  body: Draft;
  phase: "pending" | "uncertain" | "retry" | "sent" | "refused";
  through: number;
  timer?: ReturnType<typeof setTimeout>;
  error?: Error;
  started: number;
  refusal?: { error: DecisionApiError; attempt: number };
}

export interface Review {
  submission?: Submission;
  retry: boolean;
  body: Draft;
}

function refused(error: unknown): error is DecisionApiError {
  if (!(error instanceof DecisionApiError) || !error.code || error.code === "REQUEST_FAILED") return false;
  if (error.status === 503) return error.code === "BUSY" || error.code === "DECISIONS_UNAVAILABLE";
  return error.status >= 400 && error.status < 500 && error.status !== 408;
}

function rememberRefusal(write: Submission, error: DecisionApiError, attempt: number) {
  const blocks = (e: DecisionApiError) => e.code === "SESSION_REQUIRED" || e.code === "DECISIONS_UNAVAILABLE";
  const prior = write.refusal;
  if (!prior || (blocks(error) !== blocks(prior.error) ? blocks(error) : attempt > prior.attempt)) {
    write.refusal = { error, attempt };
  }
}

interface Snapshot {
  list: DecisionList | null;
  error: Error | null;
  loading: boolean;
  selected: string | null;
  card?: DecisionCard;
  blocked: boolean;
  epoch: number;
  viewVisible: boolean;
  sampledAt?: number;
  live: boolean;
  paused: boolean;
}

function empty(selected: string | null, epoch: number): Snapshot {
  return { list: null, error: null, loading: true, selected, blocked: true, epoch, viewVisible: false, live: false, paused: false };
}

function matches(card: DecisionCard, id: string | null) {
  return card.id === id || card.short_id === id;
}

function closed(card: DecisionCard) {
  return !["open", "conflicted", "answered"].includes(card.state);
}

/** Own the list, detail, and mutation lifetime together. A read generation
 * ends on hide; a viewer epoch survives Back and transient read failures. */
export class RefreshQueue {
  private state: Snapshot;
  private publish?: () => void;
  private expiry?: ReturnType<typeof setTimeout>;
  private inView = false;
  private manualOnly = false;
  private generation = 0;
  private busy = false;
  private cancel?: () => void;
  private queued = false;
  private viewer?: string;
  private session?: symbol;
  private clock?: { body: DecisionList; at: number };
  private mixed = false;
  private serial = 0;
  private writes = new Map<string, Submission>();

  constructor(private client: DecisionsClient, private params: ListParams,
    private initial: string | null, private prefix?: string,
    private window: ViewWindow = {}, private host?: Element | null) {
    this.state = empty(initial, 0);
    this.session = client.sessionId?.();
  }

  snapshot = () => this.state;
  subscribe = (notify: () => void) => {
    this.publish = notify;
    if (this.host) this.window = pageBindings.get(this.host)?.activity ?? this.window;
    document.addEventListener("visibilitychange", this.visibility);
    const observer = this.host && typeof IntersectionObserver !== "undefined"
      ? new IntersectionObserver(entries => {
        if (this.publish !== notify) return;
        const shown = entries[entries.length - 1]?.isIntersecting ?? false;
        if (shown === this.inView) return;
        this.inView = shown;
        this.visibility();
      }) : undefined;
    this.inView = !observer;
    this.manualOnly = Boolean(this.host && !observer);
    this.visibility();
    if (observer && this.host) observer.observe(this.host);
    return () => {
      observer?.disconnect();
      clearTimeout(this.expiry);
      this.publish = undefined;
      this.stop();
      for (const write of this.writes.values()) {
        clearTimeout(write.timer);
        write.timer = undefined;
        if (write.phase === "pending") {
          // A detached POST has no reliable completion signal. Preserve its
          // request key and require a newer read before offering a retry.
          write.phase = "uncertain";
          write.through = this.serial;
        }
      }
      document.removeEventListener("visibilitychange", this.visibility);
    };
  };

  private update(change: Partial<Snapshot>) {
    this.state = { ...this.state, ...change };
    this.publish?.();
  }

  private stop() {
    this.generation++;
    this.cancel?.();
    this.busy = this.queued = false;
  }

  private visible() {
    return Boolean(this.publish) && this.inView && !document.hidden && document.visibilityState !== "hidden";
  }

  private expired() {
    return this.window.until !== undefined && Date.now() >= this.window.until;
  }

  private arm() {
    clearTimeout(this.expiry);
    if (this.window.until === undefined) return;
    if (this.expired()) {
      this.stop();
      this.update({ viewVisible: this.visible(), live: false, paused: true, blocked: true });
      return;
    }
    this.expiry = setTimeout(() => this.arm(), this.window.until - Date.now());
    this.update({ viewVisible: this.visible(), live: this.visible() && !this.manualOnly, paused: false });
  }

  private visibility = () => {
    if (!this.visible()) {
      this.stop();
      this.update({ blocked: true, live: false, viewVisible: false });
      return;
    }
    const opening = this.window.until === undefined;
    if (opening) this.window.until = Date.now() + FAST_WINDOW_SECONDS * 1000;
    this.arm();
    // Unknown intersection permits one local read, not an inferred
    // interaction. The SPA route itself is an explicit page navigation.
    const page = this.host && pageBindings.has(this.host);
    if (this.manualOnly && this.state.list) return;
    if (!this.expired()) this.load(opening && (!this.manualOnly || page) ? "open" : undefined);
  };

  manual = () => {
    if (!this.visible() || !this.sameSession()) return;
    this.stop();
    this.window.until = Date.now() + FAST_WINDOW_SECONDS * 1000;
    this.arm();
    this.load("refresh");
  };

  // The POST itself is activity. Never mark its reconciliation GET too.
  written = (at: number) => {
    this.window.until = Math.max(this.window.until ?? 0, at + FAST_WINDOW_SECONDS * 1000);
    this.arm();
    this.refresh();
  };

  private reset() {
    for (const write of this.writes.values()) clearTimeout(write.timer);
    this.writes.clear();
    this.viewer = undefined;
    this.state = { ...empty(this.initial, this.state.epoch + 1), viewVisible: this.state.viewVisible, live: this.state.live, paused: this.state.paused };
    this.publish?.();
  }

  private sameSession() {
    const session = this.client.sessionId?.();
    if (session === this.session) return true;
    this.session = session;
    this.stop();
    this.reset();
    this.refresh();
    return false;
  }

  owns = (epoch: number) => Boolean(this.publish) && this.sameSession() && this.state.epoch === epoch;
  submission = (id: string) => this.writes.get(id);
  writing = (id: string) => {
    const phase = this.submission(id)?.phase;
    return phase !== undefined && phase !== "refused";
  };
  writable = (epoch: number, id: string, retry = false) => this.owns(epoch) && this.state.card?.id === id &&
    !this.state.blocked && this.visible() && !this.expired() && (!this.writing(id) || (retry && this.submission(id)?.phase === "retry"));

  submit(epoch: number, id: string, review: Review, answered: (at: number) => void) {
    const previous = this.submission(id);
    if (previous !== review.submission || review.retry !== (previous?.phase === "retry") ||
      !this.writable(epoch, id, review.retry)) return;
    const same = previous && JSON.stringify(previous.body) === JSON.stringify(review.body);
    if (review.retry && !same) return;
    const write: Submission = previous?.phase === "retry" ? previous : {
      key: same ? previous.key : newRequestKey(), body: review.body, phase: "pending",
      through: Infinity, outstanding: 0, started: 0,
    };
    const at = Date.now();
    const attempt = ++write.started;
    write.outstanding++;
    write.phase = "pending";
    write.error = undefined;
    this.writes.set(id, write);
    const attached = () => this.owns(epoch) && this.submission(id) === write && write.phase !== "sent";
    const timer = setTimeout(() => {
      if (attached() && write.timer === timer) this.unknown(write);
    }, READ_TIMEOUT_MS);
    write.timer = timer;
    this.update({});
    // This closure retains the logical submission after a read has dismissed
    // its UI. A read alone never proves that this viewer's POST succeeded.
    void this.client.answer(id, { ...write.body, request_key: write.key }).then(() => {
      write.outstanding--;
      if (!this.owns(epoch) || write.phase === "sent") return;
      clearTimeout(write.timer);
      write.phase = "sent";
      write.through = this.serial;
      if (this.submission(id) === write) this.update({});
      answered(at);
    }, (error: unknown) => {
      write.outstanding--;
      if (!attached()) return;
      if (refused(error)) rememberRefusal(write, error, attempt);
      if (!write.outstanding && write.refusal) {
        clearTimeout(write.timer);
        write.phase = "refused";
        write.error = write.refusal.error;
        this.update({});
      } else if (write.timer === timer && !write.refusal) this.unknown(write, error);
    });
  }

  private unknown(write: Submission, error?: unknown) {
    clearTimeout(write.timer);
    write.phase = "uncertain";
    write.through = this.serial;
    write.error = error instanceof DecisionApiError ? error : undefined;
    this.update({});
    this.refresh();
  }

  private reconcile(card: DecisionCard, serial: number) {
    const write = this.submission(card.id);
    if (!write || serial <= write.through) return;
    if (write.phase === "sent") this.writes.delete(card.id);
    else if (write.phase === "uncertain" || write.phase === "retry") {
      if (closed(card) || card.state === "answered") this.writes.delete(card.id);
      else write.phase = "retry";
    }
  }

  select = (id: string | null) => {
    this.update({ selected: id, card: undefined, blocked: true });
    if (id) this.refresh();
  };

  refresh = () => this.load();

  private load(activity?: ViewActivity) {
    if (!this.visible() || this.expired() || !this.sameSession()) return;
    if (this.busy) { this.queued = true; return; }
    this.busy = true;
    const generation = this.generation;
    const active = () => generation === this.generation && this.visible() && !this.expired() && this.sameSession();
    void this.read(active, ++this.serial, activity).catch((e: unknown) => {
      if (!active()) return;
      if (e instanceof ReadTimeout) this.queued = false;
      const error = e instanceof Error ? e : new Error(String(e));
      this.update({ error, blocked: true, loading: false });
    }).finally(() => {
      if (generation !== this.generation) return;
      this.busy = false;
      if (this.queued) {
        this.queued = false;
        this.refresh();
      }
    });
  }

  private accept(page: DecisionList) {
    const viewer = JSON.stringify(page.viewer ?? null);
    if (this.viewer !== undefined && viewer !== this.viewer) {
      this.reset();
      // Avoid spinning if the server continually mixes identities.
      if (!this.mixed) this.queued = true;
      this.mixed = true;
      this.update({ error: new Error("Decision viewer changed. Reloading decisions."), loading: false });
      return false;
    }
    this.viewer = viewer;
    if (page.items.some(c => matches(c, this.state.selected) && closed(c))) this.update({ blocked: true });
    return true;
  }

  // Reject even if an injected client ignores AbortSignal. Abort also keeps
  // a late response out of the real client's conditional request cache.
  private async timed<T>(load: (signal: AbortSignal) => Promise<T>): Promise<T> {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    const limit = new Promise<never>((_, reject) => {
      this.cancel = () => {
        reject(new ReadTimeout("Decision request timed out"));
        controller.abort();
      };
      timer = setTimeout(this.cancel, READ_TIMEOUT_MS);
    });
    const cancel = this.cancel;
    try {
      return await Promise.race([load(controller.signal), limit]);
    } finally {
      clearTimeout(timer);
      if (this.cancel === cancel) this.cancel = undefined;
    }
  }

  private async read(active: () => boolean, serial: number, activity?: ViewActivity) {
    const first = await this.timed(signal => this.client.list(this.params, signal, activity));
    if (!active() || !this.accept(first)) return;
    if (this.clock?.body !== first) this.clock = { body: first, at: Date.now() };
    const items = new Map(first.items.map(card => [card.id, card]));
    const seen = new Set<string>();
    let cursor = first.next_cursor;
    while (cursor) {
      if (!active()) return;
      if (seen.has(cursor)) throw new Error("Repeated decision cursor");
      seen.add(cursor);
      const page = await this.timed(signal => this.client.list({ ...this.params, cursor }, signal));
      if (!active() || !this.accept(page)) return;
      for (const card of page.items) items.set(card.id, card);
      cursor = page.next_cursor;
    }
    this.mixed = false;
    const elapsed = Math.max(0, Date.now() - this.clock.at);
    const time = Date.parse(first.now ?? "");
    const now = elapsed && Number.isFinite(time) ? new Date(time + elapsed).toISOString() : first.now;
    const list = { ...first, items: Array.from(items.values()), next_cursor: "", now };
    const id = this.state.selected;
    if (!id) {
      this.update({ list, sampledAt: Date.now(), loading: false, error: null, blocked: false });
      return;
    }
    const row = list.items.find(c => matches(c, id));
    this.update({ list, sampledAt: Date.now(), loading: false, blocked: this.state.blocked || !row || closed(row) });
    if (active()) await this.detail(id, row, active, serial);
  }

  private async detail(id: string, row: DecisionCard | undefined, active: () => boolean, serial: number) {
    try {
      const card = await this.timed(signal => this.client.show(id, signal));
      if (!active() || this.state.selected !== id) return;
      if (!matches(card, id) || (this.params.to && !row) || (this.prefix && !card.key?.startsWith(this.prefix))) {
        this.update({ card: undefined, error: new Error("Decision not found"), blocked: true });
        return;
      }
      this.reconcile(card, serial);
      this.update({ card, error: null, blocked: Boolean(row && closed(row) && !closed(card)) });
    } catch (e) {
      if (!active() || this.state.selected !== id) return;
      if (e instanceof DecisionApiError && e.status === 404) this.update({ card: undefined });
      throw e;
    }
  }
}
