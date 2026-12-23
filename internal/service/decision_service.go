// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
)

// DecisionRecord is every journal event of one request: the request first,
// then every event whose target is the request (ADR-008 section 3.3).
type DecisionRecord struct {
	requestBody string
	NodeID      string
	ID          string
	Events      []DecisionFoldEvent
	Scope       []DecisionFoldEvent // Additional scope events for folding, not presentation.
	Deletes     []DecisionDelete
	Acks        []DecisionAck
	// Local presentation facts (never part of the fold, ADR-008 section 3.3).
	LocalWrites   map[string]string        // event id -> written_as (decision_local_writes)
	LocalProofs   map[string]DecisionProof // event id -> decision_local_proofs
	FirstSeen     map[string]time.Time     // event id -> decision_first_seen.seen_at
	DeleteSeen    *time.Time               // first_seen of the matching delete event, if any
	BaselineAt    *time.Time               // decision_local_meta.baseline_at; nil = unset
	Rebuilding    bool                     // the index is serving a snapshot during a rebuild
	TicketMissing bool                     // the ticket row is absent locally
	Rows          map[string]int64         // event id -> journal row on this replica; history paging only
}

// DecisionProof holds the canonical digests of a decision written here and,
// for an answer, of the request it answered (MTIX-219.54).
type DecisionProof struct{ DecisionSHA256, RequestSHA256 string }

// DecisionAck is one local acknowledgement (decision_acks).
type DecisionAck struct {
	By, Kind string
	At       time.Time
}

// DecisionKeyHit is a stored event found by (author, request_key). DecisionID
// is the request the event belongs to (its own id for a request).
type DecisionKeyHit struct{ EventID, Kind, PayloadSHA256, DecisionID string }

// DecisionBuild is what the store hands to a write's Build callback inside the
// write transaction: the A12 ticket snapshot (raise only), the journal deletes
// that name the ticket or one of its ancestors (raise only, ADR-008 section
// 3.5) and the new event id.
type DecisionBuild struct {
	Ticket  model.DecisionTicket
	Deletes []DecisionDelete
	EventID string
}

// DecisionBuilt is the callback result. A non-empty Existing means the write
// is an identity-of-content no-op and nothing is stored.
type DecisionBuilt struct {
	Payload  []byte
	Body     string
	Existing string
}

// DecisionWrite asks the store to insert one addressed comment, its
// decision_local_writes row and the optional inbox ack in one transaction.
type DecisionWrite struct {
	CheckRequest func(author, node, body string) error
	TicketID     string // raise: the related ticket's display id
	Target       string // other kinds: the request event id
	Author, To   string
	Hop          int64
	At           time.Time
	AckAgent     string // acknowledge AckEvent in this agent's inbox, same tx
	AckEvent     string
	Build        func(DecisionBuild) (DecisionBuilt, error)
	// Fence, when set, makes the store refuse the write with
	// ErrDecisionFenceMoved if the lookups it was built from are stale
	// (MTIX-219.46).
	Fence *DecisionFence
	// RequestSHA256 is the digest of the validated request (answers only).
	RequestSHA256 string
}

// DecisionWriteResult names the stored (or already existing) event.
type DecisionWriteResult struct {
	EventID  string
	Existing bool
}

// DecisionFilter selects requests for list. Zero values match everything.
type DecisionFilter struct {
	Addressee, Asker, Category, State string
	Key                               string    // exact request key (request.key)
	Since                             time.Time // zero = no filter; unknown raised_at is excluded when set
	Limit                             int       // 0 = 50, capped at 200
	Cursor                            string    // opaque, bound to the normalised filter and viewer
	// History lists closed decisions by closing time (MTIX-219.68). Since and
	// Until are then inclusive bounds on the closing time. Until, Query and
	// Project apply only with History.
	History bool
	Until   time.Time
	Query   string // plain text, found in any letter case
	Project string // ticket prefix, exact
}

// DecisionPosition names one row of the local journal. A history cursor holds
// the position of its first page, and later pages leave out what came after it.
type DecisionPosition struct {
	Row     int64
	EventID string
}

// DecisionStore is the data port (CLAUDE.md layering: all rules live in the
// service). Lookups return ErrDecisionNotFound or ErrDecisionAmbiguous.
type DecisionStore interface {
	ResolveDecision(ctx context.Context, ref string) (string, error)
	LoadDecision(ctx context.Context, id string) (DecisionRecord, error)
	FindDecisionByKey(ctx context.Context, author, requestKey string) ([]DecisionKeyHit, error)
	DecisionsByKey(ctx context.Context, asker, key string) ([]string, error)
	ListDecisionIDs(ctx context.Context, f DecisionFilter) ([]string, error)
	WriteDecision(ctx context.Context, w DecisionWrite) (DecisionWriteResult, error)
	// RecordDecisionAck refuses with ErrDecisionFenceMoved when fence is set
	// and has moved (MTIX-219.46).
	RecordDecisionAck(ctx context.Context, id, by, kind string, at time.Time, fence *DecisionFence) error
	// CountDecisionsRaised counts requests written by asker since the time.
	CountDecisionsRaised(ctx context.Context, asker string, since time.Time) (int, error)
	// CatchUpDecisionIndex installs the index on a board that never had one
	// (MTIX-219.43) and indexes journal rows past the scan watermark
	// (MTIX-219.45), so a raise's lookups see every decision already in the
	// journal. A write only when there is work; nothing on a current index.
	CatchUpDecisionIndex(ctx context.Context) error
	// DecisionFenceToken reads the index position a write's lookups start
	// from (MTIX-219.46): the last indexed journal row and the rebuild stamp.
	DecisionFenceToken(ctx context.Context) (DecisionFence, error)
	// DecisionPosition is the last journal row the index covers; zero on a
	// board without decisions (MTIX-219.68).
	DecisionPosition(ctx context.Context) (DecisionPosition, error)
	// HoldsDecisionPosition reports whether p still names the same event. It
	// does not after the journal was discarded or rewritten.
	HoldsDecisionPosition(ctx context.Context, p DecisionPosition) (bool, error)
	// DecisionRewriteStamp changes whenever the text of a decision event was
	// replaced in the journal, and not when events are added. It is empty while
	// the index has not caught up with such a change.
	DecisionRewriteStamp(ctx context.Context) (string, error)
}

// DecisionConfig injects the clock, the hop rule and the link policy.
type DecisionConfig struct {
	RequiredLinkKind    func(string) string
	Now                 func() time.Time
	Hop                 func(to string) int64      // trigger hop + 1; nil = the process-carried rule (MTIX_WAKE_HOP + 1, FR-20.3)
	Logger              *slog.Logger               // nil = slog.Default()
	RequireLink         func(category string) bool // decisions.require_link.<category>
	MaxRefusals         func() int                 // decisions.max_refusals; nil or <= 0 = unset, needs_user never set
	AwaitingOutcomeDays func() int                 // decisions.awaiting_outcome_days; nil or <= 0 = 3
	RaisePerHour        func() int                 // decisions.raise_per_hour; nil or <= 0 = unset, no limit
}

// DecisionService holds every decision business rule (ADR-008 sections 4, 5).
type DecisionService struct {
	store DecisionStore
	cfg   DecisionConfig
	// beforeWrite, when set, runs after a write's lookups and before its
	// write transaction. Tests use it to line up two processes; nil in
	// production (MTIX-219.46).
	beforeWrite func()
	history     historySnapshots
}

// NewDecisionService builds the service. The clock is required.
func NewDecisionService(st DecisionStore, cfg DecisionConfig) (*DecisionService, error) {
	if st == nil || cfg.Now == nil {
		return nil, fmt.Errorf("decision service needs a store and a clock: %w", model.ErrInvalidInput)
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &DecisionService{store: st, cfg: cfg}, nil
}

// DecisionShortID is the d-xxxxxxxx form of a request event id. It matches the
// store projector (sha256 of the id, first 4 bytes).
func DecisionShortID(id string) string {
	d := sha256.Sum256([]byte(id))
	return fmt.Sprintf("d-%x", d[:4])
}

func (s *DecisionService) hop(to string) int64 {
	if s.cfg.Hop == nil {
		return addressedCommentHop(to, s.cfg.Logger)
	}
	return s.cfg.Hop(to)
}

// DecisionView is the show/list shape: fold result plus presentation flags.
type DecisionView struct {
	closedAt               time.Time
	PossiblePlainReplyAt   *time.Time
	requestBody            string
	NodeID                 string
	ID, ShortID, Asker, To string
	Request                *model.DecisionRequest
	Card                   DecisionFoldCard
	Events                 []DecisionFoldEvent
	Answers                []DecisionAnswerView
	RaisedAt               *time.Time        // from the request's UUIDv7; nil = unknown
	Flags                  *DecisionFlags    // nil when no viewer was given
	ClosedAt               *time.Time        // history only: time of the closing event; nil = unknown
	ClosedBy               *DecisionClosedBy // nil while the card is not closed
}

// DecisionPage is one page of List, newest first (raised_at desc, unknown
// last, then event id asc). Next is empty on the last page.
type DecisionPage struct {
	Views []DecisionView
	Next  string
	// History only. UnknownTimeLeftOut counts the cards a date filter left out
	// because their closing time is unknown. AwaitingOutcome counts the
	// answered cards that match the filters, date and state apart, and are not
	// closed because their outcome is missing.
	UnknownTimeLeftOut, AwaitingOutcome int
}

// AnswerRepeat describes the stored event matched on an answer retry or
// duplicate. It is local result data, not part of the mutation response.
type AnswerRepeat struct {
	Event                DecisionFoldEvent
	KeyReplay, Different bool
}

// DecisionResult reports one mutation.
type DecisionResult struct {
	CardUnavailable bool          `json:"-"`
	Repeat          *AnswerRepeat `json:"-"`
	EventID         string
	DecisionID      string
	State           DecisionState
	Idempotent      bool
	// Background is set when a raise wrote a decision for a person with little
	// background; nil otherwise, also on a repeat.
	Background *DecisionBackgroundGap `json:"-"`
}
