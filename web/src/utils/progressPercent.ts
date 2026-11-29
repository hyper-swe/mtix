/**
 * progressPercent — the single rounding rule for every web percent.
 *
 * Converts a 0-1 progress fraction to a whole percent that never rounds
 * partial work up: 100 only when progress >= 1, otherwise the floor capped
 * at 99, so 200/201 reads 99 and 2/3 reads 66. NaN, negative and zero read
 * 0; a value above 1 reads 100. Per MTIX-296, MTIX-294 and FR-5.7. The
 * JSON, MCP and REST surfaces keep the raw fraction; only display floors.
 */

/** Absorbs binary representation error in p*100 (0.29*100 = 28.999999999999996). */
const FLOOR_EPSILON = 1e-9;

export function progressPercent(progress: number): number {
  // A missing (undefined or null) or non-number value reads 0, never NaN.
  if (typeof progress !== "number" || Number.isNaN(progress) || progress <= 0) return 0;
  if (progress >= 1) return 100;
  return Math.min(99, Math.floor(progress * 100 + FLOOR_EPSILON));
}
