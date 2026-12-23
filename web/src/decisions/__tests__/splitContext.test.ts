import { expect, it } from "vitest";
import cases from "./context-split.json";
import { splitContext } from "../splitContext";

it.each(cases)("splits context: $name", ({ context, short, full }) => {
  expect(splitContext(context)).toEqual({ short, full });
});

it("trims the edges but retains internal spaces and background indentation", () => {
  const context = "  First  \n  Second  \n\n    Code  \n    More  ";
  expect(splitContext(context)).toEqual({ short: "First  \n  Second", full: "    Code  \n    More" });
});
