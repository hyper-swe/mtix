// Private to the SPA: a re-created page host inherits its navigation's
// deadline, not another embed's activity or viewer.
export interface ViewWindow { until?: number }
export const pageBindings = new WeakMap<Element, {
  activity: ViewWindow;
  count: (value: number) => void;
}>();
