import { describe, expect, it } from "vitest";
import { DecisionApiError, tokenFromFragment } from "../api";
import { envelope, makeCard, stubServer } from "./testkit";

describe("DecisionsClient", () => {
  it("passes through the missing-choice refusal without inferring consent from a note", async () => {
    const s = stubServer(() => [400, { error: { code: "INVALID_INPUT", message: "no option chosen",
      fix: "choose an option, or say that this is your own answer" } }]);
    const body = { note: "approve", request_key: "key" };
    await expect(s.client.answer("id1", body)).rejects.toMatchObject({ status: 400, code: "INVALID_INPUT", message: "no option chosen" });
    expect(s.calls).toHaveLength(1);
    expect(s.calls[0]?.body).toEqual(body);
  });

  it("accepts a new card and a repeat acknowledgement", async () => {
    const card = makeCard({ state: "answered" });
    const repeat = { id: card.id, event_id: "event", state: card.state, idempotent: true };
    let first = true;
    const s = stubServer(() => first ? [201, card] : [200, repeat]);
    const answer = () => s.client.answer(card.id, { request_key: "key", option: "approve" });
    const created = await answer();
    expect("schema" in created && created.schema).toBe(card.schema);
    first = false;
    const again = await answer();
    expect("idempotent" in again && again.idempotent).toBe(true);
  });

  it("sends the CSRF header and no session header before a session exists", async () => {
    const s = stubServer(() => [200, envelope([makeCard()])]);
    await s.client.list({ to: "founder", key: "k" });
    expect(s.calls[0]?.url).toBe("/api/v1/decisions?to=founder&key=k");
    expect(s.calls[0]?.headers["X-Requested-With"]).toBe("mtix");
    expect(s.calls[0]?.headers["X-Mtix-Session"]).toBeUndefined();
  });

  it("revalidates with If-None-Match and serves the cached body on 304", async () => {
    let n = 0;
    const s = stubServer((c) => (n++ === 0 ? [200, envelope([makeCard()]), { ETag: '"abc"' }] : (expect(c.headers["If-None-Match"]).toBe('"abc"'), [304, null])));
    const first = await s.client.list();
    const second = await s.client.list();
    expect(second).toBe(first);
    expect(s.calls).toHaveLength(2);
  });

  it("exchanges the one-time token, keeps the secret, and sends it on writes", async () => {
    const s = stubServer((c) => (c.url.endsWith("/session") ? [200, { secret: "s3cret" }] : [201, { id: "x", event_id: "e", state: "answered", idempotent: false }]));
    expect(s.client.hasSession()).toBe(false);
    await s.client.exchangeSession("t".repeat(43));
    expect(s.calls[0]).toMatchObject({ method: "POST", url: "/api/v1/decisions/session", body: { token: "t".repeat(43) } });
    expect(s.client.hasSession()).toBe(true);
    await s.client.answer("id1", { option: "approve", request_key: "k1", opened_links: ["https://x.test/"] });
    expect(s.calls[1]).toMatchObject({ method: "POST", url: "/api/v1/decisions/id1/answers", body: { option: "approve", request_key: "k1", opened_links: ["https://x.test/"] } });
    expect(s.calls[1]?.headers["X-Mtix-Session"]).toBe("s3cret");
  });

  it.each([["ackClosed", "ack-closed"], ["ackAttention", "ack-attention"], ["setAside", "set-aside"]] as const)("%s posts to %s", async (fn, verb) => {
    const s = stubServer(() => [200, { id: "id1", acknowledged: true }]);
    await s.client[fn]("id1");
    expect(s.calls[0]).toMatchObject({ method: "POST", url: `/api/v1/decisions/id1/${verb}` });
  });

  it("maps the error envelope to a DecisionApiError with code and fix", async () => {
    const s = stubServer(() => [401, { error: { code: "SESSION_REQUIRED", message: "a web answer session is required", fix: "run mtix decisions open" } }]);
    const err = await s.client.answer("id1", { option: "a", request_key: "k" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(DecisionApiError);
    expect(err).toMatchObject({ status: 401, code: "SESSION_REQUIRED", fix: "run mtix decisions open" });
  });

  it("survives a non-JSON error body", async () => {
    const s = stubServer(() => [502, "bad gateway"]);
    await expect(s.client.show("x")).rejects.toMatchObject({ status: 502, code: "REQUEST_FAILED" });
  });
});

describe("tokenFromFragment", () => {
  it.each([
    ["#token=" + "a".repeat(43), "a".repeat(43)],
    ["#x=1&token=" + "b".repeat(43), "b".repeat(43)],
    ["#token=short", null],
    ["", null],
    ["#token=<script>" + "c".repeat(30), null],
  ])("parses %s", (hash, want) => expect(tokenFromFragment(hash)).toBe(want));
});
