export function isBoardPath(path: string) {
  return path === "/decisions" || path.startsWith("/decisions/");
}

export function validDecisionId(id: string) {
  return id !== "history" && /^[a-zA-Z0-9_-]{1,256}$/.test(id);
}

export function decisionPath(id: string | null) {
  return id === null ? "/decisions" : "/decisions/" + encodeURIComponent(id);
}

export function visitDecision(id: string | null, replace = false) {
  if (id !== null && !validDecisionId(id)) return;
  const path = decisionPath(id);
  if (location.pathname + location.search + location.hash === path) return;
  if (replace) history.replaceState(null, "", path);
  else {
    const entry = id && location.pathname === "/decisions/history" ? history.state?.decisionEntry : undefined;
    history.pushState(entry ? { fromDecisionHistory: entry } : null, "", path);
  }
  window.dispatchEvent(new Event("mtix:board-path"));
}

export function visitHistory() {
  if (location.pathname === "/decisions/history") return;
  history.pushState(null, "", "/decisions/history");
  window.dispatchEvent(new Event("mtix:board-path"));
}

export function observeAddress(notify: () => void) {
  window.addEventListener("popstate", notify);
  window.addEventListener("mtix:board-path", notify);
  return () => {
    window.removeEventListener("popstate", notify);
    window.removeEventListener("mtix:board-path", notify);
  };
}

const returnKey = "mtix-decision-return";

// Only the verified card path belongs to the tab. Never persist the current
// URL or accept a navigation target from query or fragment fields.
export function rememberGuestCard(id?: string) {
  try {
    if (id && validDecisionId(id) && location.pathname === decisionPath(id)) {
      sessionStorage.setItem(returnKey, decisionPath(id));
    } else sessionStorage.removeItem(returnKey);
  } catch { /* Storage unavailable: stay on the board after sign-in. */ }
}

export function takeGuestCard() {
  try {
    const path = sessionStorage.getItem(returnKey);
    sessionStorage.removeItem(returnKey);
    const id = path?.slice("/decisions/".length);
    if (id && validDecisionId(id) && path === decisionPath(id)) return id;
  } catch { /* Navigation must not depend on storage. */ }
  return undefined;
}
