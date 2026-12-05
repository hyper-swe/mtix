// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

// Package publisher is the FR-21 relay publish path: it reads this
// peer's journal past a durable cursor, frames each event into the
// peer's own segment directory, and advances the cursor behind it.
//
// This is the integration layer. The frame, key, record, and lifecycle
// packages beneath it stay store-free; this package is where the
// journal meets the medium, and it reaches the store through the
// narrow interface below rather than the full store surface.
//
// Two contracts govern everything here, and both are about what must
// NOT happen:
//
//   - The cursor advances only after the append returns (FR-21 §6.2).
//     A crash in between republishes, and the duplicate is absorbed
//     downstream by event dedupe. The reverse ordering would mark
//     events published that no reader can ever receive.
//   - A publish failure is logged, counted, and retried next tick. It
//     must never fail the user's mutation and never trip the store's
//     fail-stop latch: that latch guards store integrity, and a dead
//     relay is degraded transport, not a damaged store.
package publisher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/hyper-swe/mtix/internal/format"
	"github.com/hyper-swe/mtix/internal/relay/peerid"
	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// CodePublisherDiverged is the FR-21 §9 registry code for a publisher
// whose journal no longer matches what it has already published.
const CodePublisherDiverged = "RELAY_PUBLISHER_DIVERGED"

// ErrPublisherDiverged is RELAY_PUBLISHER_DIVERGED (FR-21 §5.7).
var ErrPublisherDiverged = errors.New(CodePublisherDiverged +
	": this peer's journal no longer matches what it published")

// CodeOf returns the RELAY_* code a verdict carries, or "". Callers
// should also consult the segment package, which owns the frame codes.
func CodeOf(err error) string {
	if err != nil && errors.Is(err, ErrPublisherDiverged) {
		return CodePublisherDiverged
	}
	return ""
}

// defaultBatchLimit bounds one tick's journal read. A tick's cost
// tracks what is new, never the length of history (FR-21 §9).
const defaultBatchLimit = 500

// tailVerifyDepth is how many of this peer's own most recent published
// records the §5.7 startup check examines. A handful is enough: a
// restore rewinds the journal wholesale, so the divergence shows up
// immediately at the tail, and reading more would cost every startup to
// catch nothing extra.
const tailVerifyDepth = 8

// Journal is the store slice the publisher needs. It is deliberately
// narrow — the same shape as the inbox reader elsewhere in the tree —
// so the publish path can be driven by a fake and so this package never
// reaches for store surface it has no business touching.
type Journal interface {
	RelayPushCursor(ctx context.Context) (sqlite.RelayPushPosition, error)
	AdvanceRelayPushCursor(ctx context.Context, seq int64, nextRS uint64) error
	ResetRelayPublisher(ctx context.Context, floorSeq int64, baseRS uint64) error
	ReadRelayJournalSince(ctx context.Context, seq int64, limit int) ([]sqlite.RelayJournalEvent, error)
	MarkRelayFraming(ctx context.Context, seq int64) error
	RelayBatchBound(ctx context.Context, seq int64, limit int) (int64, error)
	LookupRelayJournalSeqs(ctx context.Context, eventIDs []string) (map[string]int64, error)
	RepublishRelayFrom(ctx context.Context, floorSeq int64) error

	// The owed rows (MTIX-112.17.16.37.2): events whose task has no framed
	// creation before them are held, released into a fresh segment once it
	// is, and committed under the publisher epoch.
	RelayOrderSubjects(ctx context.Context, eventIDs []string) (map[string]sqlite.RelayOrderEvent, error)
	RelayRootTasks(ctx context.Context, after, upTo int64) (map[string]bool, error)
	MarkRelayFramingHeld(ctx context.Context, upTo int64, held []sqlite.RelayOwedRow) error
	ReadRelayOwed(ctx context.Context) ([]sqlite.RelayOwedRow, error)
	HasRelayOwed(ctx context.Context) (bool, error)
	ReadRelayJournalEvents(ctx context.Context, eventIDs []string) ([]sqlite.RelayJournalEvent, error)
	MarkRelayReleasing(ctx context.Context, eventIDs []string) error
	RetireRelayOwed(ctx context.Context, eventIDs []string) error
	CommitRelayRelease(ctx context.Context, eventIDs []string, epoch uint16, nextRS uint64) error
	HasRelayOwedSubject(ctx context.Context, uids []string) (bool, error)

	// JournalGeneration and JournalTail are the two witnesses that bound
	// an attestation's validity (§5.7 v1.3.6). The generation is exact but
	// depends on every future author of a rowid-space reset bumping it;
	// the tail needs no cooperation from any writer but has a narrow hole
	// where a reset regrows past the old tail before the next publish.
	// Neither hole is reachable through both.
	JournalGeneration(ctx context.Context) (int64, error)
	JournalTail(ctx context.Context) (int64, error)
}

// Config configures a publisher for one peer's own segment directory.
type Config struct {
	Journal     Journal
	SegmentsDir string
	PeerID      string

	// Key is the fleet MAC key; Unauthenticated selects the §8.3 mode.
	// Exactly one of them is set, so a key that failed to load can
	// never silently downgrade a fleet to unauthenticated publishing.
	Key             []byte
	Unauthenticated bool
	KeyEpoch        uint16

	// MaxSegmentBytes is the rotation threshold; zero takes the default.
	MaxSegmentBytes int64

	// BatchLimit bounds one tick's journal read; zero takes the default.
	BatchLimit int

	Logger *slog.Logger

	// Lock is the per-store publish lock (FR-21 §6.2a item 7), shared by
	// every process that publishes for this store. Nil takes a lock of
	// its own for this one publisher (NewProcessLock); publishers that
	// must exclude each other in one process share one value.
	Lock PublishLock

	// LockWait bounds how long an entry point waits for the lock; zero
	// takes five seconds. The on-commit trigger never waits.
	LockWait time.Duration

	// OnOwedEvaluation, when set, is called once each time a pass evaluates
	// the held rows for release (design r3 section 1); tests count it.
	OnOwedEvaluation func()
}

// Stats are the counters `relay status` reports.
type Stats struct {
	// Published is the number of events framed and appended.
	Published int64

	// Failures is the number of publish passes that could not complete.
	Failures int64

	// LastError is the most recent failure, for status output.
	LastError string
}

// Publisher frames journal events into this peer's segment directory.
//
// It is not safe for concurrent use: two publishers appending would be
// two writers on one file, the exact shape the transport exists to
// avoid. The on-commit handler enforces that with its own guard.
type Publisher struct {
	cfg      Config
	log      *slog.Logger
	verified bool
	diverged bool

	// verifiedGen and verifiedTail are the journal the attestation was
	// taken against. The attestation is honored only while both still
	// hold; see verifyTail.
	verifiedGen  int64
	verifiedTail int64
	inFlight     atomic.Bool

	published int64
	failures  int64
	lastErr   string

	// forceRotate makes the next pass open a fresh segment before it
	// appends. Gap repair sets it: §6.8 re-emits into fresh segments and
	// never touches a file that already exists, so a reader's view of
	// every sealed segment stays byte-identical across a repair.
	forceRotate bool

	// evaluated is set once a pass has evaluated the owed rows; content is
	// what the segment the last pass left open holds (publisher_release.go).
	evaluated bool
	content   segContent
}

// New builds a publisher, refusing a configuration that could not
// publish.
func New(cfg Config) (*Publisher, error) {
	if cfg.Journal == nil {
		return nil, errors.New("relay publisher: journal is required")
	}
	if !peerid.Valid(cfg.PeerID) {
		return nil, fmt.Errorf("relay publisher: peer id %q is malformed", cfg.PeerID)
	}
	if cfg.Unauthenticated == (len(cfg.Key) != 0) {
		return nil, errors.New("relay publisher: exactly one of Key and Unauthenticated must be set")
	}
	if cfg.BatchLimit <= 0 {
		cfg.BatchLimit = defaultBatchLimit
	}
	if cfg.Lock == nil {
		cfg.Lock = NewProcessLock()
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Publisher{cfg: cfg, log: log}, nil
}

// Diverged reports whether the §5.7 tail-verify refused publication.
// Ingest and reads are unaffected; only this peer's publishing halts.
func (p *Publisher) Diverged() bool { return p.diverged }

// Stats returns the counters for `relay status`.
func (p *Publisher) Stats() Stats {
	return Stats{Published: p.published, Failures: p.failures, LastError: p.lastErr}
}

// PublishPending frames every journal event past the cursor and returns
// how many were appended.
//
// The order is load-bearing: read the cursor, verify the tail once per
// run, read the journal, append, and only then advance the cursor. The
// tick evaluates the owed rows for release every time (design r3
// section 1: the tick is the guarantee).
func (p *Publisher) PublishPending(ctx context.Context) (int, error) {
	release, err := p.lockStore(ctx, p.waitFor())
	if err != nil {
		return 0, err
	}
	defer release()
	return p.publishLocked(ctx, false)
}

// publishLocked is PublishPending for a caller already holding the
// publish lock. gated is true for the on-commit trigger, which evaluates
// the owed rows only when its pass framed an event of an owed task.
func (p *Publisher) publishLocked(ctx context.Context, gated bool) (int, error) {
	n, err := p.publish(ctx, gated)
	if err != nil {
		p.failures++
		p.lastErr = err.Error()
		return n, err
	}
	p.published += int64(n)
	return n, nil
}

// publish is PublishPending without the counters. A pass has three parts, in
// this order: the release run an earlier pass recorded but did not commit, the
// ordinary batch, then the held rows that became releasable.
func (p *Publisher) publish(ctx context.Context, gated bool) (int, error) {
	if p.diverged {
		return 0, p.divergedError("publication is halted until this peer is reset")
	}
	pos, err := p.cfg.Journal.RelayPushCursor(ctx)
	if err != nil {
		return 0, err
	}
	if verifyErr := p.verifyTail(ctx); verifyErr != nil {
		return 0, verifyErr
	}
	batch, err := p.readAndMark(ctx, pos.Seq)
	if err != nil {
		return 0, err
	}
	// The rows to release are decided now, at the cursor this pass started
	// from: a row is released only after the pass that framed its creation
	// (audit r3 N2: only rows at or below the cursor).
	plan, err := p.planRelease(ctx, pos, batch, gated)
	if err != nil {
		return 0, err
	}
	if len(batch.rows) == 0 && plan.empty() {
		return 0, p.advanceOverHeld(ctx, pos, batch)
	}
	adopted := &adoption{}
	pass, err := p.openPass(ctx, pos, adopted)
	if err != nil {
		return 0, err
	}
	defer func() {
		p.content = pass.content
		_ = pass.w.Close()
	}()
	// §6.2: records already on the medium past the cursor are the crash
	// window; they were verified against the publish sequence, so they are
	// committed in place and only what follows is appended.
	plan, batch.rows, err = p.fastForward(ctx, adopted, pos, plan, batch.rows, pass)
	if err != nil {
		return 0, err
	}
	// Release run recorded earlier (FR-21 §6.2a item 3: the recorded run comes
	// first in the publish sequence), then the ordinary rows, then the held rows
	// releasable now: ascending, each chunk of at most AheadBound(BatchLimit)
	// recorded, appended into a fresh segment and committed by
	// CommitRelayRelease(pos.PubEpoch) before more is appended (N1).
	n, err := p.appendRelease(ctx, pass, plan.recorded, false)
	if err != nil {
		return n, err
	}
	m, err := p.appendOrdinary(ctx, pass, batch)
	n += m
	if err != nil {
		return n, err
	}
	m, err = p.appendRelease(ctx, pass, plan.next, true)
	return n + m, err
}

// advanceOverHeld moves the cursor over a batch that held every row it read,
// so the rows behind it are not blocked (audit r3 N3). It runs only after a
// pass that has nothing to append.
func (p *Publisher) advanceOverHeld(ctx context.Context, pos sqlite.RelayPushPosition, b orderBatch) error {
	if b.last <= pos.Seq {
		return nil
	}
	return p.cfg.Journal.AdvanceRelayPushCursor(ctx, b.last, pos.NextRS)
}

// openPass opens the segment writer of a pass, rotating first when gap
// repair asked for a fresh segment.
func (p *Publisher) openPass(ctx context.Context, pos sqlite.RelayPushPosition, a *adoption) (*passWriter, error) {
	w, err := segment.NewWriter(segment.WriterConfig{
		Dir:             p.cfg.SegmentsDir,
		PeerID:          p.cfg.PeerID,
		Key:             p.cfg.Key,
		Unauthenticated: p.cfg.Unauthenticated,
		KeyEpoch:        p.cfg.KeyEpoch,
		PubEpoch:        pos.PubEpoch,
		NextRS:          pos.NextRS,
		MaxSegmentBytes: p.cfg.MaxSegmentBytes,
		AdoptAhead:      a.verifier(ctx, p.cfg.Journal, pos.Seq),
		BatchLimit:      p.cfg.BatchLimit,
	})
	if err != nil {
		return nil, fmt.Errorf("open relay segment writer: %w", err)
	}
	// A writer that failed mid-publish is discarded rather than reused:
	// the next pass builds a fresh one, which runs the §5.5 tail check
	// and rotates past whatever damage was left behind.
	pass := &passWriter{w: w, epoch: pos.PubEpoch, cursor: pos.Seq, content: p.content}
	if p.forceRotate {
		if rotateErr := w.Rotate(); rotateErr != nil {
			_ = w.Close()
			return nil, rotateErr
		}
		p.forceRotate = false
		pass.content = segFresh
	}
	if w.RecoveredFromTornTail() {
		p.log.Warn("relay publisher sealed a torn segment tail and rotated past it",
			slog.String("peer", p.cfg.PeerID), slog.Uint64("segment", w.SegmentNo()))
	}
	return pass, nil
}

// readAndMark returns the batch to frame, after the published mark covers it.
//
// A renumber rewrites a pending create in place and re-checks the mark in its
// own transaction. So the batch's upper bound is taken first (one indexed
// query), the mark is raised to it, and only then is the batch read, once: a
// renumber that committed before the mark is seen by the read, and one that
// comes after sees the mark and holds. Reading first and marking after would
// let a renumber commit between the two while the old number is framed. Rows
// inserted after the bound are cut and wait for the next tick. A crash after
// the mark but before the append only holds a later renumber, which is safe.
//
// The rows are then decided in journal order: a row of a task with no framed
// creation before it is not framed; it is recorded as held, in the same
// transaction as the mark, BEFORE the append (audit r3 N3), and the batch's
// last row, held rows included, is what the cursor advances to.
func (p *Publisher) readAndMark(ctx context.Context, after int64) (orderBatch, error) {
	none := orderBatch{last: after}
	upTo, err := p.cfg.Journal.RelayBatchBound(ctx, after, p.cfg.BatchLimit)
	if err != nil || upTo <= after {
		return none, err
	}
	if markErr := p.cfg.Journal.MarkRelayFraming(ctx, upTo); markErr != nil {
		return none, markErr
	}
	rows, err := p.cfg.Journal.ReadRelayJournalSince(ctx, after, p.cfg.BatchLimit)
	if err != nil {
		return none, err
	}
	n := len(rows)
	for n > 0 && rows[n-1].Seq > upTo {
		n--
	}
	if n == 0 {
		return none, nil
	}
	rows = rows[:n]
	publish, held, err := p.decideBatch(ctx, rows, after)
	if err != nil {
		return none, err
	}
	owedEmpty, err := p.recordHeld(ctx, rows[n-1].Seq, held)
	if err != nil {
		return none, err
	}
	return orderBatch{rows: publish, last: rows[n-1].Seq, owedEmpty: owedEmpty}, nil
}

// verifyTail is the FR-21 §5.7 startup check, run once per run before
// the first publish.
//
// It asks one question: are the events this peer already published
// still in its journal, in the same order? After an ordinary crash
// between the append and the cursor advance they are — the events were
// journaled before they were framed — so republishing is absorbed and
// publication resumes. After a restore-from-backup they are not, and
// continuing would emit different events under relay sequences readers
// have already consumed, which their monotonic watermark would silently
// discard. That is the outcome this check exists to prevent, so the
// refusal is loud and names its recovery.
//
// The comparison is ordered MEMBERSHIP, not position. A positional
// comparison against the push cursor is rejected by FR-21 §5.7: in the
// ordinary §6.2 crash window the medium is legitimately ahead of the
// cursor, so the positional reading would turn every ordinary crash
// into an operator ticket — and operators trained to reflexively reset
// a peer are their own safety hazard.
//
// ASSUMPTION, carried here because the design depends on it: the relay
// push cursor lives in the SAME STORE as the journal, so a restore
// rewinds cursor and journal together, atomically. That — together with
// the tail window ending exactly at the resume boundary, the only place
// new divergence can be emitted — is what makes ordered membership
// sound without a cursor anchor. If the relay cursors ever move out of
// the store, this argument breaks and the semantics must be revisited
// in the spec before the code.
//
// Held events (MTIX-112.17.16.37.2) keep this argument whole. A release run
// is appended ascending in journal order into a fresh segment, and only rows
// at or below the cursor are released (audit r3 N2), so the newest segment's
// tail is in journal order after a release as after an ordinary batch. A
// restart, ResetPeer or RepublishFrom never re-sends an event ahead of its
// creation: the store tx that rewinds the cursor (ResetRelayPublisher,
// RepublishRelayFrom) returns the releasing rows above the floor to held, so
// the replay frames the creation first and the release follows it.
func (p *Publisher) verifyTail(ctx context.Context) error {
	gen, tail, err := p.journalWitness(ctx)
	if err != nil {
		// Fail-secure: doubt must never be resolved into a valid
		// attestation. Returning the error halts this pass as an
		// ordinary store failure — reported, counted, retried next
		// tick — rather than granting or revoking anything.
		return err
	}
	if p.verified {
		if gen == p.verifiedGen && tail >= p.verifiedTail {
			return nil
		}
		// An integrity control that re-arms silently cannot be audited
		// (§5.7 v1.3.6): say which witness moved and how.
		p.log.Warn("relay publisher attestation voided: the journal was reset beneath it, re-verifying",
			slog.String("peer", p.cfg.PeerID),
			slog.Int64("generation_attested", p.verifiedGen), slog.Int64("generation_now", gen),
			slog.Int64("tail_attested", p.verifiedTail), slog.Int64("tail_now", tail))
		p.verified = false
	}
	ids, err := p.publishedTailIDs()
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		p.attest(gen, tail)
		return nil
	}
	seqs, err := p.cfg.Journal.LookupRelayJournalSeqs(ctx, ids)
	if err != nil {
		return err
	}

	var prev int64
	for i, id := range ids {
		seq, ok := seqs[id]
		if !ok {
			p.diverged = true
			return p.divergedError(fmt.Sprintf("published event %s is absent from the journal", format.EventID(id)))
		}
		if i > 0 && seq <= prev {
			p.diverged = true
			return p.divergedError(fmt.Sprintf("published events are out of order in the journal at %s", format.EventID(id)))
		}
		prev = seq
	}
	p.attest(gen, tail)
	return nil
}
