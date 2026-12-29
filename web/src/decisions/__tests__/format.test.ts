import { describe, expect, it } from "vitest";
import { formatAge, newRequestKey, overdueBy, plainText, safeLink } from "../format";

describe("plainText", () => {
  it.each([
    ["\u001b[31mred\u001b[0m", "red"],
    ["a\u0007b\u0000c", "abc"],
    ["keep\nnewline", "keep\nnewline"],
    ["", ""],
  ])("cleans %j", (input, want) => expect(plainText(input)).toBe(want));
  it("returns empty for null", () => expect(plainText(null)).toBe(""));
});

describe("formatAge and overdueBy", () => {
  const now = "2026-10-30T09:15:12Z";
  it.each([
    ["2026-10-30T07:01:12Z", "2h 14m"],
    ["2026-10-29T06:15:12Z", "1d 3h"],
    ["2026-10-30T09:09:12Z", "6m"],
    ["2026-10-31T00:00:00Z", "0m"],
  ])("ages %s as %s", (from, want) => expect(formatAge(from, now)).toBe(want));
  it("is empty without inputs", () => expect(formatAge(undefined, now)).toBe(""));
  it("reports overdue only past the deadline", () => {
    expect(overdueBy("2026-10-30T06:15:12Z", now)).toBe("3h 0m");
    expect(overdueBy("2026-10-30T12:00:00Z", now)).toBeNull();
    expect(overdueBy(undefined, now)).toBeNull();
  });
});

describe("safeLink (ADR-008 6.5)", () => {
  it.each([
    ["https://forge.test/o/r/pull/301", "forge.test"],
    ["http://127.0.0.1:7300/review", "127.0.0.1:7300"],
    ["http://localhost:8080/x", "localhost:8080"],
    ["http://[::1]:9/x", "[::1]:9"],
  ])("allows %s", (url, host) => expect(safeLink(url)?.host).toBe(host));
  it.each([
    "http://example.com/x", "javascript:alert(1)", "data:text/html,hi", "ftp://x.test/", "https://user:pw@evil.test/", "not a url",
    "http://127.0.0.1.evil.test/",
  ])("refuses %s", (url) => expect(safeLink(url)).toBeNull());
  it("shows the ASCII (punycode) host for a lookalike", () => {
    expect(safeLink("https://аpple.com/")?.host).toBe("xn--pple-43d.com");
  });
});

describe("newRequestKey", () => {
  it("is unique per call", () => expect(newRequestKey()).not.toBe(newRequestKey()));
});
