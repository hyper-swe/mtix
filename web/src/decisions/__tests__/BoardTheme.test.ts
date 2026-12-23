import { expect, it } from "vitest";

const sources = import.meta.glob("/src/decisions/*.{ts,tsx}", {
  query: "?raw", import: "default", eager: true,
});

it("uses app colors and type without importing the standalone element sheet", () => {
  const views = Object.entries(sources).filter(([path]) => path.endsWith(".tsx"));
  expect(views.length).toBeGreaterThan(0);
  for (const [path, source] of views) {
    expect(source, path).not.toMatch(/(?:text|bg|border|outline|ring|accent|fill|stroke)-(?:[a-z]+-\d{2,3}|black|white)\b|font-(?:sans|serif|\[)/i);
    expect(source, path).not.toMatch(/#[\da-f]{3,8}\b|\b(?:rgb|rgba|hsl|hsla|oklch)\(|fontFamily|font-family|DECISIONS_CSS/i);
  }
  expect(sources["/src/decisions/DecisionsPage.tsx"]).toContain("DecisionsApp");
  expect(sources["/src/decisions/DecisionsPage.tsx"]).not.toContain("mtix-decisions-v1");
});
