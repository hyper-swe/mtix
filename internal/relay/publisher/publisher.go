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
	"encoding/json"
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

	// KeyFor returns the key of an epoch before KeyEpoch, so this peer can
	// read its own segments from before a key rotation (MTIX-64.26). Nil
	// means only Key is held, and a segment of another epoch is refused.
	KeyFor func(epoch uint16) ([]byte, error)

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
// run, read the journal, append, and only then advance the cursor.
func (p *Publisher) PublishPending(ctx context.Context) (int, error) {
	release, err := p.lockStore(ctx, p.waitFor())
	if err != nil {
		return 0, err
	}
	defer release()
	return p.publishLocked(ctx)
}

// publishLocked is PublishPending for a caller already holding the
// publish lock.
func (p *Publisher) publishLocked(ctx context.Context) (int, error) {
	n, err := p.publish(ctx)
	if err != nil {
		p.failures++
		p.lastErr = err.Error()
		return n, err
	}
	p.published += int64(n)
	return n, nil
}

// publish is PublishPending without the counters.
func (p *Publisher) publish(ctx context.Context) (int, error) {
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
	rows, err := p.readAndMark(ctx, pos.Seq)
	if err != nil || len(rows) == 0 {
		return 0, err
	}

	adopted := &adoption{}
	wcfg := p.writerConfig()
	wcfg.PubEpoch, wcfg.NextRS = pos.PubEpoch, pos.NextRS
	wcfg.AdoptAhead = adopted.verifier(ctx, p.cfg.Journal, pos.Seq)
	w, err := segment.NewWriter(wcfg)
	if err != nil {
		return 0, fmt.Errorf("open relay segment writer: %w", err)
	}
	// A writer that failed mid-publish is discarded rather than reused:
	// the next pass builds a fresh one, which runs the §5.5 tail check
	// and rotates past whatever damage was left behind.
	defer func() { _ = w.Close() }()

	if p.forceRotate {
		if rotateErr := w.Rotate(); rotateErr != nil {
			return 0, rotateErr
		}
		p.forceRotate = false
	}
	if w.RecoveredFromTornTail() {
		p.log.Warn("relay publisher sealed a torn segment tail and rotated past it",
			slog.String("peer", p.cfg.PeerID), slog.Uint64("segment", w.SegmentNo()))
	}

	// §6.2: records already on the medium past the cursor are the crash
	// window; they were verified against the journal, so the cursor moves
	// over them and only what follows is appended.
	rows, err = p.fastForward(ctx, adopted, rows, w)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return p.appendRows(ctx, rows, w)
}

// writerConfig is the part of the segment writer's configuration that does
// not depend on the cursor. Every read of this peer's own segments takes its
// scan options from it, so the writer, the tail check and republish all
// select keys by the same rule.
func (p *Publisher) writerConfig() segment.WriterConfig {
	return segment.WriterConfig{
		Dir:             p.cfg.SegmentsDir,
		PeerID:          p.cfg.PeerID,
		Key:             p.cfg.Key,
		Unauthenticated: p.cfg.Unauthenticated,
		KeyEpoch:        p.cfg.KeyEpoch,
		KeyFor:          p.cfg.KeyFor,
		MaxSegmentBytes: p.cfg.MaxSegmentBytes,
		BatchLimit:      p.cfg.BatchLimit,
	}
}

// appendRows frames each row and advances the cursor behind the batch.
func (p *Publisher) appendRows(ctx context.Context, rows []sqlite.RelayJournalEvent, w *segment.Writer) (int, error) {
	appended := 0
	for _, row := range rows {
		payload, marshalErr := json.Marshal(row.Event)
		if marshalErr != nil {
			return appended, fmt.Errorf("encode event %s: %w", format.EventID(row.Event.EventID), marshalErr)
		}
		if _, appendErr := w.Append(payload); appendErr != nil {
			// Everything appended before this point is real and on the
			// medium; bank it so the retry starts from here rather than
			// republishing what already landed.
			return appended, p.bank(ctx, rows, appended, w, appendErr)
		}
		appended++
	}
	if err := p.cfg.Journal.AdvanceRelayPushCursor(ctx, rows[len(rows)-1].Seq, w.NextRS()); err != nil {
		return appended, err
	}
	return appended, nil
}

// readAndMark returns the rows to frame, after the published mark covers them.
//
// A renumber rewrites a pending create in place and re-checks the mark in its
// own transaction. So the batch's upper bound is taken first (one indexed
// query), the mark is raised to it, and only then is the batch read, once: a
// renumber that committed before the mark is seen by the read, and one that
// comes after sees the mark and holds. Reading first and marking after would
// let a renumber commit between the two while the old number is framed. Rows
// inserted after the bound are cut and wait for the next tick. A crash after
// the mark but before the append only holds a later renumber, which is safe.
func (p *Publisher) readAndMark(ctx context.Context, after int64) ([]sqlite.RelayJournalEvent, error) {
	upTo, err := p.cfg.Journal.RelayBatchBound(ctx, after, p.cfg.BatchLimit)
	if err != nil || upTo <= after {
		return nil, err
	}
	if markErr := p.cfg.Journal.MarkRelayFraming(ctx, upTo); markErr != nil {
		return nil, markErr
	}
	rows, err := p.cfg.Journal.ReadRelayJournalSince(ctx, after, p.cfg.BatchLimit)
	if err != nil {
		return nil, err
	}
	n := len(rows)
	for n > 0 && rows[n-1].Seq > upTo {
		n--
	}
	return rows[:n], nil
}

// bank advances the cursor over the records that did land before an
// append failed, then returns the failure.
//
// Advancing here is safe for the same reason the ordinary path is: the
// bytes are already on the medium. Skipping this would republish them
// next tick, which is merely wasteful — but leaving the cursor behind a
// growing prefix makes every retry longer than the last.
func (p *Publisher) bank(ctx context.Context, rows []sqlite.RelayJournalEvent, appended int, w *segment.Writer, cause error) error {
	if appended == 0 {
		return cause
	}
	if err := p.cfg.Journal.AdvanceRelayPushCursor(ctx, rows[appended-1].Seq, w.NextRS()); err != nil {
		return errors.Join(cause, err)
	}
	return cause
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

// journalWitness reads the two facts an attestation is bound to.
func (p *Publisher) journalWitness(ctx context.Context) (gen, tail int64, err error) {
	if gen, err = p.cfg.Journal.JournalGeneration(ctx); err != nil {
		return 0, 0, err
	}
	if tail, err = p.cfg.Journal.JournalTail(ctx); err != nil {
		return 0, 0, err
	}
	return gen, tail, nil
}

// attest records that the tail-verify passed against this journal. The
// witness is stored WITH the verdict, never separately: an attestation
// that does not say what it attested to is the defect this closes.
func (p *Publisher) attest(gen, tail int64) {
	p.verified = true
	p.verifiedGen = gen
	p.verifiedTail = tail
}

// publishedTailIDs returns the event ids of the last records this peer
// published, newest segment last.
func (p *Publisher) publishedTailIDs() ([]string, error) {
	segs, _, err := segment.ListSegments(p.cfg.SegmentsDir)
	if err != nil {
		return nil, err
	}
	if len(segs) == 0 {
		return nil, nil
	}
	newest := segs[len(segs)-1]
	// The newest segment is the active tail, so a torn frame at its end
	// is an append in flight rather than damage.
	opts := p.writerConfig().ScanOptions()
	res, err := segment.ScanFile(newest.Path, opts)
	if errors.Is(err, segment.ErrIncomplete) && crashedHeader(newest.Path) {
		// A kill during segment creation left a header-only newest
		// segment (MTIX-302). It holds no record and the writer replaces
		// it, so the published tail is the segment before it, if any.
		if len(segs) == 1 {
			return nil, nil
		}
		res, err = segment.ScanFile(segs[len(segs)-2].Path, opts)
	}
	if err != nil {
		return nil, fmt.Errorf("verify relay tail: %w", err)
	}
	records := res.Records
	if len(records) > tailVerifyDepth {
		records = records[len(records)-tailVerifyDepth:]
	}
	ids := make([]string, 0, len(records))
	for _, rec := range records {
		var e struct {
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(rec.Payload, &e); err != nil || e.EventID == "" {
			return nil, fmt.Errorf("verify relay tail: record at rs %d carries no event id", rec.RS)
		}
		ids = append(ids, e.EventID)
	}
	return ids, nil
}

// divergedError renders a divergence refusal, naming its recovery. Per
// the FR-21 §9 house rule, an error that does not name the next command
// is a bug — and this one arrives through an innocent operation, so the
// operator has no other clue what to do next.
func (p *Publisher) divergedError(detail string) error {
	return fmt.Errorf("%w: %s; run `mtix sync relay reset-peer` to declare a new publisher epoch",
		ErrPublisherDiverged, detail)
}

// ResetPeer is the operator-gated recovery of FR-21 §5.7: bump the
// publisher epoch, restart relay sequences at a declared base, and
// republish from a safe floor into fresh segments.
//
// Readers accept the transition because every frame carries the epoch
// under its MAC, re-applied history dedupes, and post-restore events
// arrive at a (pub_epoch, rs) nobody has consumed — so nothing is
// silently dropped and nothing is auto-picked.
func (p *Publisher) ResetPeer(ctx context.Context, floorSeq int64, baseRS uint64) error {
	release, lockErr := p.lockStore(ctx, p.waitFor())
	if lockErr != nil {
		return lockErr
	}
	defer release()
	// Read the witness BEFORE mutating anything: a reset that succeeded
	// but could not be attested would re-verify on the next publish,
	// find the pre-reset history absent, and diverge again — making the
	// operator's recovery a no-op. Failing first leaves the peer exactly
	// as it was, still refusing, still recoverable.
	gen, tail, err := p.journalWitness(ctx)
	if err != nil {
		return err
	}
	if err := p.cfg.Journal.ResetRelayPublisher(ctx, floorSeq, baseRS); err != nil {
		return err
	}
	p.diverged = false
	// The medium is deliberately ahead of the journal now, so this
	// attestation is granted rather than derived — bound to the same
	// witness so an ordinary reset afterwards still voids it.
	p.attest(gen, tail)
	p.log.Warn("relay publisher reset after a restore; republishing under a new epoch",
		slog.String("peer", p.cfg.PeerID), slog.Int64("floor", floorSeq), slog.Uint64("base_rs", baseRS))
	return nil
}

// OnCommit returns the post-mutation trigger of FR-21 §6.2 — cheap,
// best-effort, and incapable of failing the mutation that fired it.
//
// The guard is not optional. This handler runs inside the store's
// post-commit callback and its own cursor advance commits, so without
// it that write would re-enter the same handler and recurse until the
// stack gave out. A pass already in flight simply returns: the tick is
// the guarantee, and this trigger is only the fast path.
func (p *Publisher) OnCommit() func() {
	return func() {
		if !p.inFlight.CompareAndSwap(false, true) {
			return
		}
		defer p.inFlight.Store(false)
		release, err := p.lockStore(context.Background(), 0)
		if err != nil {
			// A holder is mid-batch; the tick is the guarantee.
			if !errors.Is(err, ErrPublishBusy) {
				p.log.Warn("relay publish lock unavailable; retrying next tick",
					slog.String("peer", p.cfg.PeerID), slog.Any("error", err))
			}
			return
		}
		defer release()
		if _, err := p.publishLocked(context.Background()); err != nil {
			p.log.Warn("relay publish failed; retrying next tick",
				slog.String("peer", p.cfg.PeerID), slog.Any("error", err))
		}
	}
}

// crashedHeader reports whether path is a segment creation killed before its
// header was whole; a read fault answers false so the scan verdict stands.
func crashedHeader(path string) bool {
	ok, err := segment.IsCrashedHeader(path)
	return err == nil && ok
}
