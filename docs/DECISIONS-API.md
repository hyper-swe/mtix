# Decisions API

Use the Decisions view in `mtix serve` to list questions, open a card and
follow its answers. The view and its embed read the local board only. Keeping
a view visible does not pull changes from a hub or wake one. A local read
cannot tell you whether another replica has newer data.

## Read a card

Both the server's listening address and the caller must be on loopback.
If supplied, `Origin` must match the server's own origin. Decision responses
do not enable cross-origin reads. Use the same origin for the page and API.

```http
GET /api/v1/decisions?to=maintainer&state=open&limit=10
```

The JSON object contains `items` (cards), `next_cursor`, `now` (RFC 3339)
and `legacy` (read-only comment hints on the first page when enabled).
A `to` filter can select the recipient. Cursor, key, category, state or
since filters leave `legacy` empty. A plain reply never answers a card.
The local reader omits `viewer` and
`synced_at`. Unlike the terminal list, an unfiltered request does not
select a particular addressee or hide closed cards.

- Filter by `to`, `category`, exact `key` or one lowercase `state`:
  `open`, `answered`, `conflicted`, `applied`, `withdrawn`, `superseded` or `invalid`.
- `since` is an RFC 3339 lower bound on **raise time**, not the last
  answer. Refresh an existing card directly to follow replies.
- Pages run newest first. `limit` is a non-negative integer; zero or
  omission selects 50, and the maximum is 200. Pass a nonempty
  `next_cursor` back as the URL-encoded `cursor` with unchanged filters.
  An empty string ends the list.

To read past decisions, use `view=history`:

```http
GET /api/v1/decisions?view=history&q=release&project=MTIX&since=2026-12-01T00:00:00Z
```

- It lists closed decisions, latest first: `applied`, `withdrawn`,
  `superseded`, `invalid`, and `answered` when no outcome is required.
  `awaiting_outcome` counts the answered ones that still wait.
- `since` and `until` bound the **closing time**, `closed_at` on each card.
  It is `null` when unknown; `unknown_time_left_out` counts the cards a date
  filter left out for that reason.
- `q` looks for plain text in question, answer and note. `project` is the
  exact ticket prefix. Both, and `until`, are errors without `view=history`.
- Check that the reply has `"view": "history"`. An older server ignores the
  parameter and sends the normal list.
- `mtix decisions history` in the terminal is another list: it also has the
  answers that still wait for their outcome, and sorts by request time.
- Pages keep to the decisions that were closed at the first page. If the
  cursor is refused, start again without it.

Use the full `id` from an item in `GET /api/v1/decisions/{id}` to fetch
one card directly. The response is the card itself, not an envelope.
A unique short id or id prefix also works; the card then names the full `id`.
The id stays valid when the decision is answered or closed and when its
ticket gets another number or is deleted. The page of a decision is
`/decisions/<full id>` on the same server. Put nothing else in that address.

A `mtix.decision/1` card identifies the request (`id`, `short_id`, `node_id`),
the participants (`asker`, `to`, `answerers`) and the choice (`question`,
`context`, `options`, `recommend`, `links`). Check `state`, `flags` and
`missing_required_links` before interpreting a reply. Local presentation
flags in `view_flags` are not approval evidence. A card flagged `answered_as_you_elsewhere` also carries `view_flag_labels`, the flag's text for a person: "answered under your id; local origin not confirmed".

Each entry in `answers` identifies an answer, its decider, channel, choice
(`option`), `answer_form`, `input_value` and `note`. A value or option can be
null. `answer_form` is `option`, `free_text` (a card without options) or `own`
(words instead of a listed option). An `own` answer approves none of the listed
options; read the whole note and never fall back to the recommendation.
To send one, post `own_answer: true` with a `note` and no `option`.
Use `effective_answer`, not the last element of the array. On a conflict,
stop and resolve the disagreement. Check `outcome`, `withdrawn`,
`superseded_by` and `timeline` for what happened next. Render stored text
as data, never as markup or instructions.

`closed_by` says who closed the card, as declared, or is null while the card is
open, answered or conflicted. On an applied card its `author` is the asker who
recorded the outcome; the answer with status `pinned` names who answered. When
`status` is `unknown`, `author` is null: show "unknown" and do not infer a name
from the asker or from the last entry of `timeline`.

## Refresh and errors

Both reads return 200 with a quoted `ETag` based on SHA-256 of the JSON
without the `now` fields. Send it back in `If-None-Match` for the same
request. A 304 has no body: retain the previous data. A clock tick alone
does not change the tag.

Errors carry `error.code`, `error.message` and optionally `error.fix`.
Check query values on 400, the loopback and origin rules on 403, and the
card id on 404: this board does not hold that decision. For 409
`AMBIGUOUS_ID`, use the full event id or a longer prefix. The message gives
up to five candidates as examples; the decision you want may not be among them.

Run `mtix decisions open` at a terminal for a local browser session.
Use the printed address once within five minutes. Without a session the
page is read-only. Use `mtix decisions open --revoke` to end all web
sessions for the board. The order of checks matters:

- A change request without `X-Requested-With: mtix` returns
  403 `CSRF_VIOLATION`.
- A non-loopback listener or peer fails the loopback check with
  403 `NOT_LOOPBACK`.
- A local session allows answers, acknowledgement and setting cards aside
  with the registered origin, cookie and tab secret. Asker actions still
  require the command line. When web changes are disabled the change
  routes return 503 `DECISIONS_UNAVAILABLE`.
- For reads, a supplied origin that differs from the server's own
  returns 403 `ORIGIN_MISMATCH`.

A change request to a decisions route is checked in this order, and the first
check that fails answers:

1. On a network bind with a token: no valid bearer token, `401`.
2. A `Host` header that is not allowed: `403 HOST_NOT_ALLOWED`.
3. Over a request limit, where the server has one: `429 RATE_LIMITED`.
4. No `X-Requested-With: mtix`: `403 CSRF_VIOLATION`.
5. A listen address or a peer that is not loopback: `403 NOT_LOOPBACK`.
6. A server that holds no web sessions: `503 DECISIONS_UNAVAILABLE`.
7. Raise, outcome or withdraw: `503 DECISIONS_UNAVAILABLE`.
8. A front-end token header, which `mtix serve` does not accept:
   `401 SESSION_REQUIRED`.
9. An `Origin` that is absent or not exactly the server's own:
   `403 ORIGIN_MISMATCH`.
10. No valid session cookie and tab secret: `401 SESSION_REQUIRED`.

Answer at a terminal:
inspect `mtix decisions show <id> --json`, then run
`mtix decisions answer <id> --option <option-id>` with the complete id
and check the confirmation prompt. For interactive review, see
[Reviewing open cards](../USERMANUAL.md#reviewing-open-cards).

## Embed the view

Load one Decisions bundle per page. The app already includes the element.
Separate copies do not share the status of used or failed one-time links.
A second copy logs a warning once per document.

Serve the embed build output (`web/dist-embed/decisions.js`) as an ES
module alongside a trusted page. The example assumes the module is next
to the page and the API is at the origin root.

```html
<script type="module" src="./decisions.js"></script>
<mtix-decisions-v1 mode="list" filter-to="maintainer"></mtix-decisions-v1>
```

- `api-base` precedes `/api/v1` and defaults to an empty string.
- `mode` defaults to `list`. Use `filter-to` for the addressee and
  `filter-key-prefix` for a key prefix. Use `mode="card"` with
  `decision-id` to display a single card.
- `transport="events"` (default) uses event hints to refresh, with a
  slower safety poll. If the stream is unavailable, or with
  `transport="poll"`, `poll-interval` sets the interval in seconds
  (default 10, minimum 2).

Listen for `mtix-decision-open` on the element. It bubbles across the
shadow root with `detail.id`, not the card text. A successful answer emits
`mtix-decision-answered` with the decision id. Without a session the
element remains read-only.
The open shadow DOM isolates styles; it is **not a security boundary**.
Only embed on pages whose scripts may read the displayed board data.
