// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package relaygate_test

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

const (
	// fuzzSeed fixes the offsets so a failure replays; it is printed with
	// every iteration's parameters.
	fuzzSeed       = 0x6491
	fuzzIterations = 50
	readerID       = "fedcba9876543210"
)

// readerKillStore simulates kill -9 of the reader: either an apply that dies
// at the applyAt-th record (its transaction rolls back, as a killed process's
// does), or a death after the applies and before the cursor advance.
type readerKillStore struct {
	tick.StackStore
	applyAt    int
	applies    int
	killCursor bool
}

func (k *readerKillStore) ApplyRelayEvent(ctx context.Context, tx *sql.Tx, e *model.SyncEvent) error {
	k.applies++
	if k.applyAt > 0 && k.applies == k.applyAt {
		// The process dies after the apply and before the commit: the
		// transaction rolls back as a killed process's does.
		if err := k.StackStore.ApplyRelayEvent(ctx, tx, e); err != nil {
			return err
		}
		panic(errKilled)
	}
	return k.StackStore.ApplyRelayEvent(ctx, tx, e)
}

func (k *readerKillStore) AdvanceRelayIngestCursor(ctx context.Context, peer string, pos sqlite.RelayIngestPosition) error {
	if k.killCursor {
		panic(errKilled)
	}
	return k.StackStore.AdvanceRelayIngestCursor(ctx, peer, pos)
}

// killedReaderPass runs one reader pass that dies as store dictates.
func killedReaderPass(t *testing.T, g gateRelay, store *readerKillStore) {
	t.Helper()
	cfg := g.peers[1]
	store.StackStore = cfg.Store
	cfg.Store = store
	stack, err := tick.Open(cfg)
	require.NoError(t, err)
	survive(t, stack)
}

// lenientMediumRecords counts the whole records on peer i's medium, reading
// every segment as active so a torn tail left by a kill counts what precedes it.
func lenientMediumRecords(t *testing.T, g gateRelay, i int) uint64 {
	t.Helper()
	var n uint64
	for _, f := range g.segments(t, i) {
		res, err := segment.ScanFile(f.Path, segment.ScanOptions{Key: g.key, ExpectPeerID: g.peers[i].PeerID})
		require.NoError(t, err)
		n += uint64(len(res.Records))
	}
	return n
}

// fuzzCase is one seeded crash: how many events were in flight, where the
// publisher's append was cut, and how the reader died.
type fuzzCase struct {
	batch      int
	cut        int64
	applyAt    int
	killCursor bool
}

func (c fuzzCase) String() string {
	return fmt.Sprintf("seed=%#x batch=%d cut=%d applyAt=%d killCursor=%v",
		fuzzSeed, c.batch, c.cut, c.applyAt, c.killCursor)
}

// runFuzzCase kills the publisher and the reader as c says, restarts both and
// requires convergence with every event applied and published once.
func runFuzzCase(t *testing.T, c fuzzCase) {
	g := newGateRelay(t, publisherID, readerID)
	g.createNodes(t, 0, 1, 1)
	g.pass(t, 0)
	g.pass(t, 1)

	g.createNodes(t, 0, 2, 1+c.batch)
	killedPublishKeeping(t, g, 0, func(newBytes int64) int64 { return min(c.cut, newBytes) })
	killedReaderPass(t, g, &readerKillStore{applyAt: c.applyAt, killCursor: c.killCursor})

	total := 2 + c.batch
	g.pass(t, 0) // publisher restart
	g.createNodes(t, 0, total, total)
	g.pass(t, 0)
	for range 3 {
		stack, err := tick.Open(g.peers[1])
		require.NoError(t, err)
		_, err = stack.Ingestor.IngestAll(t.Context())
		require.NoError(t, err, "%s", c)
	}

	want := make([]string, 0, total)
	for n := 1; n <= total; n++ {
		want = append(want, fmt.Sprintf("TEST-%d", n))
	}
	require.Equal(t, want, g.storedNodes(t, 1, total), "%s", c)
	rows, distinct := eventCounts(t, g, 1)
	require.Equal(t, total, rows, "%s: every event applied", c)
	require.Equal(t, rows, distinct, "%s: no event applied twice", c)
	require.Equal(t, uint64(total), lenientMediumRecords(t, g, 0), "%s: each event published once", c)
	res := g.pass(t, 1)
	require.Empty(t, res.Ingest.Stalls, "%s", c)
	requireCursorAtTail(t, g, c, total)
}

// requireCursorAtTail requires the reader's durable watermark to sit at the
// last published segment and at the total record sequence: dedupe on
// applied_events alone would let convergence pass with a cursor that never moved.
func requireCursorAtTail(t *testing.T, g gateRelay, c fuzzCase, total int) {
	t.Helper()
	files := g.segments(t, 0)
	require.NotEmpty(t, files, "%s", c)
	pos, err := g.sql(1).RelayIngestCursor(t.Context(), publisherID)
	require.NoError(t, err)
	require.Equal(t, files[len(files)-1].No, pos.SegmentNo, "%s: cursor segment is the last published", c)
	require.Equal(t, uint64(total), pos.RS, "%s: cursor rs is the last published record", c)
}

// TestRelayGate_KillPublisherAndReaderAtFuzzedOffsets_ConvergesExactlyOnce is
// FR-21 §11.2 (MTIX-64.9.1): the publisher is cut at a seeded byte offset of
// its in-flight append and the reader dies mid-apply or before its cursor
// advance, 50 times. After restart both stores converge and each event's
// effect applies once.
func TestRelayGate_KillPublisherAndReaderAtFuzzedOffsets_ConvergesExactlyOnce(t *testing.T) {
	rng := rand.New(rand.NewPCG(fuzzSeed, fuzzSeed^0x9e3779b9))
	t.Logf("fuzz seed %#x, %d iterations", fuzzSeed, fuzzIterations)
	for i := 0; i < fuzzIterations; i++ {
		c := fuzzCase{batch: 1 + rng.IntN(3), cut: rng.Int64N(1600)}
		switch rng.IntN(3) {
		case 0:
			c.applyAt = 1 + rng.IntN(c.batch)
		case 1:
			c.killCursor = true
		}
		t.Run(fmt.Sprintf("iter_%02d", i), func(t *testing.T) { runFuzzCase(t, c) })
	}
}
