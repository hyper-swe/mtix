/**
 * REST client for the decisions routes (ADR-008 section 9.2), the real client
 * the Decisions view runs on. It sends X-Requested-With: mtix, the per-tab
 * session secret as X-Mtix-Session (section 6.2), and keeps the last ETag and
 * body in memory to send If-None-Match itself (section 9.2, no-store).
 * Implements MTIX-219.20 (B3).
 */
import type { AnswerBody, AnswerResult, DecisionCard, DecisionList } from "./types";

/** An adapter or service refusal: {error:{code,message,fix}} (decisions_errors.go). */
export class DecisionApiError extends Error {
  constructor(public readonly status: number, public readonly code: string, message: string, public readonly fix: string, public readonly savedEvent?: string) {
    super(message);
    this.name = "DecisionApiError";
  }
}

export interface ListParams {
  view?: "history"; q?: string; project?: string; until?: string; limit?: number;
  to?: string; state?: string; key?: string; category?: string; since?: string; cursor?: string }

export type ViewActivity = "open" | "refresh";

export interface DecisionsClient {
  list(params?: ListParams, signal?: AbortSignal, activity?: ViewActivity): Promise<DecisionList>;
  show(id: string, signal?: AbortSignal): Promise<DecisionCard>;
  answer(id: string, body: AnswerBody): Promise<AnswerResult>;
  ackClosed(id: string): Promise<void>;
  ackAttention(id: string): Promise<void>;
  setAside(id: string): Promise<void>;
  /** Exchange the one-time token from the open URL fragment for the session secret. */
  sessionId?(): symbol;
  exchangeSession(token: string, current?: () => boolean, signal?: AbortSignal): Promise<void>;
  hasSession(): boolean;
}

export interface ClientOptions {
  /** Path prefix or origin placed before /api/v1; empty for same origin. */
  apiBase?: string;
  fetchImpl?: typeof fetch;
  storage?: Pick<Storage, "getItem" | "setItem">;
}

const SESSION_HEADER = "X-Mtix-Session";

function secretKey(base: string): string { return `mtix-decisions-secret:${base}`; }

// Removing the previous value is durable across a reload of the cleaned URL.
// If storage itself is unavailable, also fail closed for every client here.
const suspended = new Set<string>();
// Only this runtime knows an exchange superseded older marks. Reloading on
// an older marked entry after success elsewhere retires the new session too:
// the person must open the link again rather than risk using an old viewer.
const replaced = new Set<string>();

function recoveryBases(): string[] {
  const bases: unknown = history.state?.mtixDecisionRecovery;
  return Array.isArray(bases) ? bases.filter((v): v is string => typeof v === "string") : [];
}

export function recoveryPhase(base: string) {
  if (recoveryBases().includes(base)) {
    if (replaced.has(base)) markRecovery(base, false);
    else retireSession(base);
  }
  if (suspended.has(base)) return "failed";
  return replaced.has(base) ? "open" : undefined;
}

function markRecovery(base: string, pending: boolean) {
  const bases = new Set(recoveryBases());
  if (bases.has(base) === pending) return;
  if (pending) bases.add(base);
  else bases.delete(base);
  const state = { ...history.state };
  if (bases.size) state.mtixDecisionRecovery = [...bases];
  else delete state.mtixDecisionRecovery;
  history.replaceState(state, "");
}

export function retireSession(base: string) {
  replaced.delete(base);
  suspended.add(base);
  try {
    window.sessionStorage.removeItem(secretKey(base));
    if (!window.sessionStorage.getItem(secretKey(base))) return;
  } catch { /* try overwriting instead */ }
  try {
    window.sessionStorage.setItem(secretKey(base), "");
    if (!window.sessionStorage.getItem(secretKey(base))) return;
  } catch { /* record the failure outside storage */ }
  markRecovery(base, true);
}

async function toError(res: Response, answerId?: string): Promise<DecisionApiError> {
  const body = (await res.json().catch(() => ({}))) as { saved?: boolean; id?: string; event_id?: string; error?: { code?: string; message?: string; fix?: string } | string };
  const e = typeof body.error === "object" && body.error !== null ? body.error : { message: String(body.error ?? "") };
  const message = typeof e.message === "string" && e.message.trim() ? e.message : undefined;
  const code = message && typeof e.code === "string" && e.code.trim() ? e.code : "REQUEST_FAILED";
  return new DecisionApiError(res.status, code, message ?? `Request failed with status ${res.status}`,
    typeof e.fix === "string" ? e.fix : "",
    answerId && res.status === 500 && code === "INTERNAL_ERROR" && body?.saved === true &&
      body.id === answerId && typeof body.event_id === "string" ? body.event_id : undefined);
}

/** Build a client. The ETag cache is per client instance and per URL. */
export function createDecisionsClient(opts: ClientOptions = {}): DecisionsClient {
  const base = (opts.apiBase ?? "").replace(/\/+$/, "");
  const doFetch = opts.fetchImpl ?? ((...a: Parameters<typeof fetch>) => fetch(...a));
  const key = secretKey(base);
  let writable = false;
  const readSecret = () => {
    if (!opts.storage && recoveryPhase(base) === "failed") return null;
    try {
      const storage = opts.storage ?? window.sessionStorage;
      const value = storage.getItem(key);
      if (value && !writable && !opts.storage) {
        // A read-only tab cannot safely replace a stored session. Check once
        // without copying the credential into another key.
        storage.setItem(key, value);
        writable = true;
      }
      return value || null;
    } catch {
      if (!opts.storage) retireSession(base);
      return null;
    }
  };
  const cache = new Map<string, { etag: string; body: unknown }>();
  let identity = Symbol();
  let lastSecret = readSecret();
  let cacheSession = readSecret();
  const requests = new Map<string, symbol>();
  const url = (p: string): string => `${base}/api/v1/decisions${p}`;

  async function send(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<Response> {
    const headers: Record<string, string> = { "X-Requested-With": "mtix" };
    const secret = readSecret();
    if (secret) headers[SESSION_HEADER] = secret;
    if (body !== undefined) headers["Content-Type"] = "application/json";
    return doFetch(url(path), { method, headers, signal, body: body === undefined ? undefined : JSON.stringify(body), cache: "no-store" });
  }

  async function getCached<T>(path: string, signal?: AbortSignal, activity?: ViewActivity): Promise<T> {
    const secret = readSecret();
    if (cacheSession !== secret) {
      cache.clear();
      requests.clear();
      cacheSession = secret;
    }
    const request = Symbol();
    requests.set(path, request);
    const hit = cache.get(path);
    const headers: Record<string, string> = { "X-Requested-With": "mtix" };
    if (secret) headers[SESSION_HEADER] = secret;
    if (hit) headers["If-None-Match"] = hit.etag;
    // Activity describes this read, not a separate cached representation.
    const extra = activity ? (path.includes("?") ? "&" : "?") + "activity=" + activity : "";
    const res = await doFetch(url(path + extra), { method: "GET", headers, signal, cache: "no-store" });
    if (res.status === 304 && hit) return hit.body as T;
    if (!res.ok) throw await toError(res);
    const parsed = (await res.json()) as T;
    const etag = res.headers.get("ETag");
    if (!signal?.aborted && requests.get(path) === request) {
      if (etag) cache.set(path, { etag, body: parsed });
      else cache.delete(path);
      requests.delete(path);
    }
    return parsed;
  }

  async function posted<T>(response: Promise<Response>, answerId?: string): Promise<T> {
    const res = await response;
    if (!res.ok) throw await toError(res, answerId);
    return (await res.json()) as T;
  }

  function post<T>(path: string, body: unknown, signal?: AbortSignal) {
    return posted<T>(send("POST", path, body, signal));
  }

  const ack = async (id: string, verb: string): Promise<void> => { await post(`/${encodeURIComponent(id)}/${verb}`, {}); };

  return {
    list(params = {}, signal, activity) {
      const q = new URLSearchParams();
      for (const [k, v] of Object.entries(params)) if (v) q.set(k, String(v));
      const qs = q.toString();
      return getCached<DecisionList>(qs ? `?${qs}` : "", signal, activity);
    },
    show: (id, signal) => getCached<DecisionCard>(`/${encodeURIComponent(id)}`, signal),
    answer: (id, body) => posted<AnswerResult>(send("POST", `/${encodeURIComponent(id)}/answers`, body), id),
    ackClosed: (id) => ack(id, "ack-closed"),
    ackAttention: (id) => ack(id, "ack-attention"),
    setAside: (id) => ack(id, "set-aside"),
    sessionId() {
      const value = readSecret();
      if (lastSecret !== value) { lastSecret = value; identity = Symbol(); }
      return identity;
    },
    exchangeSession(token, current, signal) {
      return post<{ secret: string }>("/session", { token }, signal).then(({ secret }) => {
        if (signal?.aborted || (current && !current())) return;
        if (!secret || typeof secret !== "string") throw new Error("Missing session");
        try {
          const storage = opts.storage ?? window.sessionStorage;
          storage.setItem(key, secret);
          if (storage.getItem(key) !== secret) throw new Error("Session unavailable");
          writable = true;
          if (!opts.storage) {
            markRecovery(base, false);
            suspended.delete(base);
            replaced.add(base);
          }
        } catch {
          if (!opts.storage) retireSession(base);
          throw new Error("Session storage unavailable");
        }
      });
    },
    hasSession: () => Boolean(readSecret()),
  };
}

/** Read a one-time token from a URL fragment such as "#token=abc" (DESIGN-ASSUMPTION: the fragment key is "token"). */
export function tokenFromFragment(hash: string): string | null {
  const m = /^#(?:.*&)?token=([A-Za-z0-9_-]{16,128})(?:&.*)?$/.exec(hash);
  return m?.[1] ?? null;
}
