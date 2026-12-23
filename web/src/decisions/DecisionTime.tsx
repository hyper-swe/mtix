import { formatAge, plainText } from "./format";

export function DecisionTime({ value, now, label }: { value: string; now?: string; label?: string }) {
  const date = new Date(value);
  if (!Number.isFinite(date.getTime())) return <>{plainText(value)}</>;
  const future = now && date.getTime() > Date.parse(now);
  const age = future ? formatAge(now, value) : formatAge(value, now);
  const relative = age && (future ? ` (in ${age})` : ` (${age} ago)`);
  return <time dateTime={value} title={value} aria-label={label ?? value}>{date.toLocaleString()}{relative}</time>;
}
