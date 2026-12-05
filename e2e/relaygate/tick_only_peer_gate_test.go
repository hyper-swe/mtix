// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package relaygate_test

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/hyper-swe/mtix/internal/relay/retention"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

// doctorRow is one entry of `mtix doctor --json`.
type doctorRow struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// doctorRows runs doctor on the peer and returns its rows by check id. Doctor
// exits non-zero when any row fails, so the exit status is not asserted here:
// the rows are the evidence.
func doctorRows(t *testing.T, p *cliPeer) map[string]doctorRow {
	t.Helper()
	res := p.run("doctor", "--json")
	var rows []doctorRow
	require.NoError(t, json.Unmarshal([]byte(res.Stdout), &rows), "doctor --json output:\n%s", res.All())
	byID := make(map[string]doctorRow, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	return byID
}

// ingestedRS reads, from this peer's status, the relay sequence it has ingested
// from the named peer.
func ingestedRS(t *testing.T, p *cliPeer, from string) int {
	t.Helper()
	re := regexp.MustCompile(regexp.QuoteMeta(from) + `\s+ingested segment \d+ rs (\d+)`)
	m := re.FindStringSubmatch(p.must("sync", "relay", "status"))
	require.Len(t, m, 2, "status lists %s", from)
	n, err := strconv.Atoi(m[1])
	require.NoError(t, err)
	return n
}

// publishedRS reads, from this peer's status, the relay sequence it has
// published through.
func publishedRS(t *testing.T, p *cliPeer) uint64 {
	t.Helper()
	m := regexp.MustCompile(`published through rs (\d+)`).FindStringSubmatch(p.must("sync", "relay", "status"))
	require.Len(t, m, 2, "status says how far this peer has published")
	n, err := strconv.ParseUint(m[1], 10, 64)
	require.NoError(t, err)
	return n
}

// publishedAck is the position the publisher's side of the medium holds for
// reader's read of pub: the reader's durable cursor reconciled into its
// acks.json (what §6.7 has the reader do on a tick), then read back as the
// publisher would read it. The reader runs no process while its store is read.
//
// KNOWN GAP, MTIX-64.10: the acks writer has no production caller, so a shipped
// `mtix sync relay tick` never writes acks.json; the reconcile step here stands
// in for the caller MTIX-64.10 adds. The inbox ack itself is local to the
// acknowledging store (no sync event carries it), so this read position is the
// only ack that can reach a publisher.
func publishedAck(t *testing.T, relay string, reader, pub *cliPeer) retention.Position {
	t.Helper()
	st, err := sqlite.New(reader.dbPath(), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	dir := filepath.Join(relay, tick.PeersDirName, reader.id)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	_, _, err = retention.ReconcileAcks(t.Context(), dir, []string{pub.id}, st)
	require.NoError(t, err)
	require.NoError(t, st.Close())
	acks, err := retention.ReadAcks(dir)
	require.NoError(t, err)
	return acks[pub.id]
}

// TestRelayGate_TickOnlyPeer_ConvergesOnManualTickWithoutWakeRungs is FR-21
// §11.9 (MTIX-64.9.2) through the real CLI. A peer with sync.relay.poll_interval
// 0 runs no daemon and no timer: it converges on its next `mtix sync relay
// tick` (§6.6), an event addressed to its agent reaches that agent's inbox and
// acking it there takes effect, its own work reaches the publisher, the
// position it has read to is what the publisher's side of the medium records
// as its ack, and `mtix doctor` reports the wake rungs it lacks as
// unreachable-in-this-build info rows, never as failures. The unit form is
// internal/relay/tick/nodaemon_test.go.
func TestRelayGate_TickOnlyPeer_ConvergesOnManualTickWithoutWakeRungs(t *testing.T) {
	bin := buildMtix(t)
	origin, relay := startRelay(t, bin)
	seat := joinByClone(t, bin, "tick-only", "fedcba9876543210", origin, relay)
	seat.must("config", "set", "sync.relay.poll_interval", "0")
	seat.must("agent", "register", "seat-agent")

	// Setup constraints, both shipped behaviour and neither a workaround: a relay
	// peer with no hub refuses root tasks, so every task is created under TEST-1;
	// and `mtix agent allow` is the trust gate for an inbox fed by a foreign
	// event, so the addressed event stays held until the operator allows the agent.
	origin.child("created while the seat was away")
	origin.must("comment", "TEST-1", "addressed to the seat", "--to", "seat-agent")
	origin.tick()
	var addressedSeq string

	t.Run("one manual tick converges and fills the inbox", func(t *testing.T) {
		require.NotContains(t, seat.titles(), "created while the seat was away", "nothing arrives before the tick")
		require.Regexp(t, `applied [1-9]`, seat.tick())
		require.Empty(t, missing(origin.eventIDs(), seat.eventIDs()), "one tick took in everything published")
		require.Contains(t, seat.titles(), "created while the seat was away")
		seat.must("agent", "allow", "seat-agent", "--yes")
		inbox := seat.must("inbox", "--agent", "seat-agent", "--json")
		require.Contains(t, inbox, "addressed to the seat", "an addressed event reaches the inbox with no daemon")
		var events []struct {
			Seq int `json:"seq"`
		}
		require.NoError(t, json.Unmarshal([]byte(inbox), &events))
		require.Len(t, events, 1)
		addressedSeq = strconv.Itoa(events[0].Seq)
	})

	t.Run("its own work flows back to the publisher", func(t *testing.T) {
		seat.must("comment", "TEST-1", "written on the tick-only seat")
		require.Regexp(t, `published [1-9]`, seat.tick())
		origin.tick()
		require.Empty(t, missing(seat.eventIDs(), origin.eventIDs()), "the seat's events reached the publisher")
		require.Positive(t, ingestedRS(t, origin, seat.id), "the publisher reports how far it read the seat")
	})

	t.Run("an inbox ack takes effect and the seat's read position reaches the publisher", func(t *testing.T) {
		require.Equal(t, "1", strings.TrimSpace(seat.must("inbox", "--count", "--agent", "seat-agent")))
		seat.must("inbox", "ack", addressedSeq, "--agent", "seat-agent")
		require.Equal(t, "0", strings.TrimSpace(seat.must("inbox", "--count", "--agent", "seat-agent")),
			"the acked event leaves the seat's inbox")
		require.Contains(t, seat.must("inbox", "--history", "--agent", "seat-agent"), "acked at",
			"the ack is recorded against the addressed event")
		origin.tick() // publishes the seat's comment onward, so the seat has more to read
		seat.tick()

		ack := publishedAck(t, relay, seat, origin)
		require.Equal(t, publishedRS(t, origin), ack.RS,
			"the position the publisher's side records for the seat is the head the publisher published")
		require.Positive(t, ack.RS)
		require.Equal(t, uint64(ingestedRS(t, seat, origin.id)), ack.RS, "and it is what the seat's own status reports")
	})

	t.Run("doctor reports absent wake rungs as info, not broken", func(t *testing.T) {
		rows := doctorRows(t, seat)
		cadence := rows["sync.relay-poll-cadence"]
		require.Equal(t, "pass", cadence.Status)
		require.Contains(t, cadence.Detail, "tick-only peer (poll_interval 0)")
		require.Contains(t, cadence.Detail, "mtix sync relay tick")
		absent := 0
		for id, row := range rows {
			if !strings.HasPrefix(id, "wake.") && !strings.HasPrefix(id, "sync.relay-") {
				continue
			}
			require.NotEqual(t, "fail", row.Status, "%s must not report an absent rung as broken: %s", id, row.Detail)
			if strings.Contains(row.Detail, "not reachable in this build") {
				require.Equal(t, "info", row.Status, id)
				absent++
			}
		}
		require.Positive(t, absent, "doctor says which rungs are not reachable, in those words")
		require.Contains(t, rows["wake.listener.routes"].Detail, "inbox-only")
	})
}
