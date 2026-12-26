import { useLayoutEffect, useRef } from "react";

const rows = (area: HTMLElement) => Array.from(area.querySelectorAll<HTMLElement>("article[data-decision-id]"));

export function focusLocalAlert(alert: HTMLElement | null) {
  if (!alert) return;
  const tree = alert.getRootNode() as Document | ShadowRoot;
  if (alert.closest("article")?.parentElement?.contains(tree.activeElement)) alert.focus();
}

function remember(row: HTMLElement) {
  const control = row.matches("[data-section], [data-reveal]");
  const toggles = Array.from(row.closest(".mtix-d-list")?.querySelectorAll<HTMLElement>("[data-section]") ?? []);
  const following = control ? toggles.slice(toggles.indexOf(row) + 1).map(el => el.dataset.section) : [];
  const siblings = rows(row.closest("ul") ?? row);
  const index = siblings.indexOf(row);
  const section = row.closest("section")?.getAttribute("aria-label") ?? row.closest("ul")?.getAttribute("aria-label");
  return { row, section, following, ids: [row, siblings[index + 1], siblings[index - 1]].map(el => el?.dataset.decisionId) };
}

function recover(area: HTMLElement, mark: ReturnType<typeof remember>) {
  const visible = rows(area);
  const target = mark.ids.map(id => visible.find(row => row.dataset.decisionId === id)).find(Boolean);
  const toggle = Array.from(area.querySelectorAll<HTMLButtonElement>("button[data-section]"))
    .find(button => button.dataset.section === mark.section);
  const next = Array.from(area.querySelectorAll<HTMLElement>("[data-section]"))
    .find(button => mark.following.includes(button.dataset.section));
  (target ?? toggle ?? next ?? area.querySelector("h1"))?.focus();
}

export function lostFocus(area: HTMLElement) {
  const tree = area.getRootNode();
  return document.activeElement === document.body ||
    (tree instanceof ShadowRoot && document.activeElement === tree.host && !tree.activeElement);
}

export function restoreLocalFocus(button: HTMLButtonElement | null) {
  const area = button?.closest("article")?.parentElement;
  if (!area) return;
  const tree = area.getRootNode() as Document | ShadowRoot;
  if (area.contains(tree.activeElement) || lostFocus(area)) button?.focus();
}

/** Keep focus inside this view only if it owned focus at the transition. */
export function useDecisionFocus(selected: string | null) {
  const root = useRef<HTMLDivElement>(null);
  const mark = useRef<ReturnType<typeof remember>>();
  const entering = useRef(false);
  const returning = useRef(false);
  useLayoutEffect(() => {
    if (selected) return;
    const outside = (event: FocusEvent) => {
      if (root.current && !event.composedPath().includes(root.current)) mark.current = undefined;
    };
    document.addEventListener("focusin", outside, true);
    return () => document.removeEventListener("focusin", outside, true);
  }, [selected]);
  useLayoutEffect(() => {
    const area = root.current;
    if (!area) return;
    if (selected && entering.current) {
      const heading = area.querySelector<HTMLElement>("article h2[tabindex]");
      if ((area.getRootNode() as Document | ShadowRoot).activeElement !== area) entering.current = false;
      else if (heading) { entering.current = false; heading.focus(); }
    }
    const last = mark.current;
    if (selected || !last) return;
    if (returning.current || (!last.row.isConnected && lostFocus(area))) {
      returning.current = false;
      mark.current = undefined;
      recover(area, last);
    }
  });
  function track(target: HTMLElement) {
    const row = target.closest<HTMLElement>("article[data-decision-id], [data-section], [data-reveal]");
    mark.current = row ? remember(row) : undefined;
  }
  function enter(id: string) {
    const area = root.current;
    if (!area) return;
    const row = rows(area).find(item => item.dataset.decisionId === id);
    if (row) mark.current = remember(row);
    entering.current = true;
    area.focus();
  }
  function back() { entering.current = false; returning.current = true; }
  return { root, enter, back, track };
}
