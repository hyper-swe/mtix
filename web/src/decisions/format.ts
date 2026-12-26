/**
 * Pure display helpers: ages, overdue, plain-text cleaning and link safety
 * (ADR-008 sections 6.4 and 6.5). Implements MTIX-219.20 (B3).
 */

/** Remove ANSI escape sequences and control characters from untrusted plain text (section 6.8). */
export function plainText(s: string | null | undefined): string {
  if (!s) return "";
  // eslint-disable-next-line no-control-regex -- stripping terminal escapes and C0/C1 controls is the point
  return s.replace(/\u001b\[[0-9;?]*[ -/]*[@-~]/g, "").replace(/[\u0000-\u0008\u000b-\u001f\u007f-\u009f\u061c\u200e\u200f\u202a-\u202e\u2066-\u206f]/g, "");
}

/** "2h 14m" style age between two RFC 3339 instants; "" when either is unknown. */
export function formatAge(from: string | null | undefined, now: string | undefined): string {
  if (!from || !now) return "";
  const ms = Date.parse(now) - Date.parse(from);
  if (!Number.isFinite(ms) || ms < 0) return "0m";
  const mins = Math.floor(ms / 60000);
  const d = Math.floor(mins / 1440), h = Math.floor((mins % 1440) / 60), m = mins % 60;
  if (d > 0) return `${d}d ${h}h`;
  if (h > 0) return `${h}h ${m}m`;
  return `${m}m`;
}

/** Hours-and-minutes the deadline has been passed by, or null when not overdue (derived at read time, section 3.4). */
export function overdueBy(deadline: string | undefined, now: string | undefined): string | null {
  if (!deadline || !now) return null;
  const late = Date.parse(now) - Date.parse(deadline);
  if (!Number.isFinite(late) || late <= 0) return null;
  return formatAge(deadline, now);
}

/** A review link renders first (ADR-008 section 9.4); other links keep their order. */
export function orderLinks<T extends { kind: string }>(links: T[]): T[] {
  return [...links].sort((a, b) => Number(b.kind === "review") - Number(a.kind === "review"));
}

export interface SafeLink { href: string; host: string }

const LOOPBACK = new Set(["127.0.0.1", "[::1]", "localhost"]);

/**
 * Apply the link allowlist: https anywhere; http only to loopback on any port.
 * The host comes from the WHATWG URL parser, so it is ASCII (punycode) (section 6.5).
 */
export function safeLink(raw: string): SafeLink | null {
  let u: URL;
  try { u = new URL(raw); } catch { return null; }
  if (u.username || u.password) return null;
  if (u.protocol === "https:" || (u.protocol === "http:" && LOOPBACK.has(u.hostname))) {
    return { href: u.href, host: u.host };
  }
  return null;
}

/** A fresh idempotency key for one answer attempt. */
export function newRequestKey(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") return crypto.randomUUID();
  return `k-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

/** RFC 3492 decode for the tooltip only. Navigation and visible attribution
 * always use the browser's ASCII host. Reject non-round-tripping labels. */
function displayLabel(label: string): string {
  if (!label.startsWith("xn--")) return label;
  const encoded = label.slice(4);
  const end = encoded.lastIndexOf("-");
  const output = end < 0 ? [] : Array.from(encoded.slice(0, end));
  let pos = end + 1, n = 128, i = 0, bias = 72;
  while (pos < encoded.length) {
    const old = i;
    let weight = 1;
    for (let k = 36; ; k += 36) {
      const digit = "abcdefghijklmnopqrstuvwxyz0123456789".indexOf(encoded.charAt(pos++));
      if (digit < 0 || pos > encoded.length) return label;
      i += digit * weight;
      if (!Number.isSafeInteger(i)) return label;
      const t = Math.min(26, Math.max(1, k - bias));
      if (digit < t) break;
      weight *= 36 - t;
    }
    const size = output.length + 1;
    let delta = Math.floor((i - old) / (old === 0 ? 700 : 2));
    delta += Math.floor(delta / size);
    bias = 0;
    while (delta > 455) { delta = Math.floor(delta / 35); bias += 36; }
    bias += Math.floor(36 * delta / (delta + 38));
    n += Math.floor(i / size);
    if (n > 0x10ffff) return label;
    i %= size;
    output.splice(i++, 0, String.fromCodePoint(n));
  }
  return output.join("");
}

export function displayHost(host: string): string {
  if (!host.includes("xn--")) return host;
  const decoded = host.replace(/xn--[a-z0-9-]+/g, displayLabel);
  try { return new URL("https://" + decoded).host === host ? decoded : host; }
  catch { return host; }
}
