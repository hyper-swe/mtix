import { expect, it, vi } from "vitest";

it("warns once per document when a second decisions bundle starts", async () => {
  const doc = document.implementation.createHTMLDocument();
  const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
  try {
    for (let n = 0; n < 3; n++) {
      vi.resetModules();
      const copy = await import("../sessionStore");
      copy.documentSessions(doc);
      copy.documentSessions(doc);
      expect(warn).toHaveBeenCalledTimes(n === 0 ? 0 : 1);
    }
    expect(warn).toHaveBeenCalledWith("Load only one Decisions bundle per page. Separate copies do not share session state.");
  } finally {
    warn.mockRestore();
    vi.resetModules();
  }
});
