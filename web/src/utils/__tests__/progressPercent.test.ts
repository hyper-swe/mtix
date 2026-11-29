import { describe, it, expect } from "vitest";
import { progressPercent } from "../progressPercent";

/**
 * MTIX-296 (FR-5.7): one shared floor for every web percent. Partial work
 * never rounds up, and only a complete value (>= 1) reads 100.
 */
describe("progressPercent", () => {
  const cases: Array<[string, number, number]> = [
    ["0/1", 0 / 1, 0],
    ["1/1", 1 / 1, 100],
    ["199/200", 199 / 200, 99],
    ["200/201", 200 / 201, 99],
    ["999/1000", 999 / 1000, 99],
    ["1/3", 1 / 3, 33],
    ["2/3 floors, not rounds", 2 / 3, 66],
    ["0.29 exact decimal", 0.29, 29],
    ["0.57 exact decimal", 0.57, 57],
    ["half", 0.5, 50],
    ["just below one", 1 - Number.EPSILON, 99],
    ["NaN", Number.NaN, 0],
    ["negative", -1, 0],
    ["negative infinity", Number.NEGATIVE_INFINITY, 0],
    ["above one", 2.5, 100],
    ["positive infinity", Number.POSITIVE_INFINITY, 100],
  ];

  it.each(cases)("%s", (_name, input, want) => {
    expect(progressPercent(input)).toBe(want);
  });

  // A missing or non-number value (an API field that is absent or null) reads 0,
  // never NaN (MTIX-296 round 2).
  const missing: Array<[string, unknown]> = [
    ["undefined", undefined],
    ["null", null],
    ["string", "0.5"],
    ["object", {}],
  ];

  it.each(missing)("non-number %s reads 0", (_name, input) => {
    expect(progressPercent(input as number)).toBe(0);
  });
});
