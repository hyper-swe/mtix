import { pageBindings } from "./pageBinding";
import { isBoardPath, takeGuestCard, visitDecision } from "./address";
import { recoveryPhase, retireSession, type DecisionsClient } from "./api";

type Session = { phase: "mounting" | "none" | "opening" | "open" | "failed"; error?: string; routeNotice?: boolean };
type View = { host?: Element | null; base: string; client: DecisionsClient; notify: () => void };
type Attempt = { returnId?: string; controller: AbortController; owner: View; token: string; href: string; timer?: ReturnType<typeof setTimeout> };
const mounting: Session = { phase: "mounting" };
const none: Session = { phase: "none" };
const initial: Session = { phase: "opening" };
// Distinct links can replace each other at the very same address. Retain
// only a small replay hint, never credentials. The server enforces single use.
function replayMark(value: string) {
  let a = 0, b = 0;
  for (let i = 0; i < value.length; i++) {
    a = Math.imul(a, 31) + value.charCodeAt(i);
    b = Math.imul(b, 131) + value.charCodeAt(i);
  }
  return (a >>> 0) * 0x200000 + (b & 0x1fffff);
}

function failure(reason: string) {
  return { phase: "failed" as const, error: reason + ". Request a new link." };
}

const stores = new WeakMap<Document, SessionStore>();

const bundleMarker = Symbol.for("mtix.decisions.bundle.v1");
const thisBundle = Symbol();

export function noteDecisionBundle(doc: Document & { [bundleMarker]?: symbol | true }) {
  const owner = doc[bundleMarker];
  if (owner === undefined) doc[bundleMarker] = thisBundle;
  else if (owner !== thisBundle && owner !== true) {
    doc[bundleMarker] = true;
    console.warn("Load only one Decisions bundle per page. Separate copies do not share session state.");
  }
}

export function documentSessions(doc: Document) {
  noteDecisionBundle(doc);
  let store = stores.get(doc);
  if (!store) { store = new SessionStore(); stores.set(doc, store); }
  return store;
}

function takeTokens(hash?: string) {
  const parts = (hash ?? location.hash).slice(1).split("&");
  const tokens: string[] = [];
  const rest = parts.filter(part => {
    if (!/^token(?:=|$)/.test(part)) return true;
    tokens.push(part.slice(6));
    return false;
  });
  if (tokens.length && hash === undefined) {
    const suffix = rest.length ? "#" + rest.join("&") : "";
    history.replaceState(history.state, "", location.href.split("#")[0] + suffix);
  }
  return [...new Set(tokens)];
}

/** One ordered subscription list and one active navigation per document.
 * Result state survives the last unsubscribe, but an abandoned POST cannot
 * install a session. Injected fragments use an isolated store in tests. */
export class SessionStore {
  private views = new Set<View>();
  private sessions = new Map<string, Session>();
  private consumed = new Set<number>();
  private attempt?: Attempt;
  private simulated = false;
  private route?: { returnId?: string; tokens: string[]; href: string; timer: ReturnType<typeof setTimeout>;
    until: number; dropped: (message: string) => void; ready: boolean };

  // This is not a subscription: a pending route must never own an exchange
  // until discovery succeeds and the same-origin Decisions page subscribes.
  enterRoute(available: boolean | undefined, dropped: (message: string) => void) {
    if (this.route && this.route.href !== location.href) this.dropRoute();
    if (!isBoardPath(location.pathname)) return;
    const tokens = takeTokens(location.hash);
    // Scrub in one replacement before discovery. Only the root keeps unrelated
    // query and fragment fields, preserving their original encoding.
    const root = location.pathname === "/decisions" || location.pathname === "/decisions/";
    const clean = (raw: string) => raw.slice(1).split("&").filter(part => {
      const fields = new URLSearchParams(part);
      return !fields.has("token") && !fields.has("open");
    }).join("&");
    const query = root && clean(location.search);
    const fragment = root && clean(location.hash);
    const target = (root ? "/decisions" : location.pathname) + (query ? "?" + query : "") + (fragment ? "#" + fragment : "");
    if (target !== location.pathname + location.search + location.hash) history.replaceState(history.state, "", target);
    if (tokens.length) {
      retireSession("");
      if (this.attempt) this.finish(this.attempt, "Address changed");
      this.publish("", initial);
      const pending = takeGuestCard();
      this.route = { returnId: root ? pending : undefined, tokens, href: location.href, timer: setTimeout(this.dropRoute, 30_000),
        until: Date.now() + 30_000, dropped, ready: false };
    }
    if (!this.route) return;
    if (available === false || Date.now() >= this.route.until) this.dropRoute();
    else {
      this.route.ready = available === true;
      if (this.route.ready) this.readAddress();
    }
  }

  disposeRoute(stillMounted: () => boolean) {
    const pending = this.route;
    if (!pending) return;
    void Promise.resolve().then(() => {
      if (this.route === pending && !stillMounted()) this.dropRoute();
    });
  }

  dropRoute = () => {
    const link = this.route;
    if (!link) return;
    clearTimeout(link.timer);
    this.route = undefined;
    link.tokens.length = 0;
    const session = { ...failure("Session link interrupted"), routeNotice: true };
    this.publish("", session);
    link.dropped(session.error);
  };

  leavePage = () => {
    this.dropRoute();
    if (this.attempt) this.finish(this.attempt, "Session opening interrupted");
  };

  // Reading a badge must not subscribe as a token owner or reuse a failed session.
  canReadBadge(base: string) {
    const phase = this.sessions.get(base)?.phase;
    return phase !== "failed" && phase !== "opening";
  }

  binding(base: string, client: DecisionsClient, hash?: string, host?: Element | null) {
    const view: View = { base, client, host, notify: () => {} };
    return {
      snapshot: () => this.views.has(view) ? this.sessions.get(base) ?? none : mounting,
      subscribe: (notify: () => void) => {
        view.notify = notify;
        this.views.add(view);
        this.simulated = hash !== undefined;
        if (!this.simulated) {
          this.reconcile(base);
          window.addEventListener("hashchange", this.navigate);
          window.addEventListener("popstate", this.navigate);
        }
        document.addEventListener("visibilitychange", this.start);
        this.readAddress(hash);
        return () => this.remove(view);
      },
    };
  }

  private remove(view: View) {
    this.views.delete(view);
    if (!this.views.size) {
      window.removeEventListener("hashchange", this.navigate);
      window.removeEventListener("popstate", this.navigate);
      document.removeEventListener("visibilitychange", this.start);
    }
    const active = this.attempt;
    if (active?.owner === view) {
      // A synchronous strict-mode resubscription keeps the same binding.
      void Promise.resolve().then(() => {
        if (!this.views.has(view)) this.finish(active, "Session opening interrupted");
      });
    }
  }

  private publish(base: string, session: Session) {
    this.sessions.set(base, session);
    for (const view of this.views) if (view.base === base) view.notify();
  }

  private reconcile(base: string) {
    const phase = this.sessions.get(base)?.phase;
    if (phase === "opening") return;
    const recovery = recoveryPhase(base);
    if (recovery === "failed" && phase !== "failed") {
      this.publish(base, failure("Previous session suspended"));
    } else if (recovery === "open" && phase !== "open") {
      this.publish(base, { phase: "open" });
    }
  }

  private navigate = () => {
    this.readAddress();
    for (const base of new Set([...this.views].map(view => view.base))) this.reconcile(base);
  };

  private readAddress(hash?: string) {
    // Custom elements subscribe to results, but only the SPA's registered
    // page may consume a route. A directly mounted app has no element host.
    const views = [...this.views];
    const page = views.find(v => v.base === "" && v.host && pageBindings.has(v.host));
    const owner = page ?? (this.route ? undefined : views.find(v => !v.host));
    if (!owner || (owner.host && !isBoardPath(location.pathname))) return;
    let returnId: string | undefined;
    let tokens = takeTokens(hash);
    if (tokens.length && !this.simulated) retireSession(owner.base);
    if (hash === undefined && this.route) {
      if (this.route.href !== location.href || Date.now() >= this.route.until) this.dropRoute();
      else if (this.route.ready && owner.base === "" && !document.hidden) {
        returnId = this.route.returnId;
        tokens = this.route.tokens.splice(0);
        clearTimeout(this.route.timer);
        this.route = undefined;
      }
    }
    const active = this.attempt;
    if (active && !this.views.has(active.owner)) this.finish(active, "Session opening interrupted");
    if (!tokens.length) {
      if (active && active.href !== location.href) this.finish(active, "Address changed");
      return;
    }
    const token = tokens[0] ?? "";
    const mark = replayMark(token);
    if (this.simulated && this.consumed.has(mark)) return;
    if (active) this.finish(active, "Address changed");
    if (tokens.length !== 1 || !/^[A-Za-z0-9_-]{16,128}$/.test(token)) {
      this.publish(owner.base, failure("Invalid or conflicting session tokens"));
      return;
    }
    if (this.consumed.has(mark)) {
      this.publish(owner.base, failure("Session link already used"));
      return;
    }
    this.consumed.add(mark);
    this.attempt = { returnId, controller: new AbortController(), owner, token, href: location.href };
    this.publish(owner.base, initial);
    this.start();
  }

  private start = () => {
    if (!document.hidden && this.route?.ready && this.views.size) this.readAddress();
    const job = this.attempt;
    if (!job || document.hidden || job.timer !== undefined || !this.views.has(job.owner)) return;
    if (!this.simulated && job.href !== location.href) { this.navigate(); return; }
    const current = () => this.attempt === job && this.views.has(job.owner) &&
      (this.simulated || job.href === location.href);
    job.timer = setTimeout(() => this.finish(job, "Session request timed out"), 10_000);
    const token = job.token;
    job.token = "";
    void job.owner.client.exchangeSession(token, current, job.controller.signal).then(
      () => this.finish(job, current() ? undefined : "Address changed"),
      () => this.finish(job, "Session request failed"));
  };

  private finish(job: Attempt, error?: string) {
    if (this.attempt !== job) return;
    job.token = "";
    this.attempt = undefined;
    clearTimeout(job.timer);
    if (error) job.controller.abort();
    if (!error && job.returnId && job.href === location.href && job.owner.host &&
      pageBindings.has(job.owner.host) && location.pathname === "/decisions") {
      visitDecision(job.returnId, true);
    }
    this.publish(job.owner.base, error ? failure(error) : { phase: "open" });
  }
}
