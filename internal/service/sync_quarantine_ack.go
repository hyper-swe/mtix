// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/hyper-swe/mtix/internal/sync/validator"
)

// maxQuarantineAcknowledgementReasonBytes bounds immutable operator input (MTIX-187.2).
const maxQuarantineAcknowledgementReasonBytes = 500

// errNotRefusedForNodeID is the refusal of a retained event that is valid and
// not one the clone marked: only the state of the store can still make it
// eligible (QuarantineAcknowledgeable).
var errNotRefusedForNodeID = fmt.Errorf("retained event is not refused for an invalid node id: %w", model.ErrInvalidInput)

// SetMaxLamportJumpSource wires the reader of sync.max_lamport_jump, so the
// acknowledgement judges an event's clock by the bound a pull uses
// (MTIX-112.17.16.54).
func (s *SyncService) SetMaxLamportJumpSource(read func() int64) { s.maxLamportJump = read }

// AcknowledgeQuarantine accepts one invalid-node-id pull/sweep, one orphaned dependent the clone quarantined (MTIX-95.37.1), or one pulled event
// that needs a task missing here (MTIX-112.17.16.54), as unapplied on this replica. It preserves the raw quarantine, retries and every sync clock
// and reports valid repeats without replacing the first receipt (MTIX-187.2).
func (s *SyncService) AcknowledgeQuarantine(ctx context.Context, eventID, actor, reason string) (QuarantineAcknowledgementResult, error) {
	var empty QuarantineAcknowledgementResult
	if strings.TrimSpace(eventID) == "" {
		return empty, fmt.Errorf("event id is required: %w", model.ErrInvalidInput)
	}
	if !model.IsValidAuthorID(actor) || strings.TrimSpace(reason) == "" {
		return empty, fmt.Errorf("a valid author and nonblank reason are required: %w", model.ErrInvalidInput)
	}
	if len(reason) > maxQuarantineAcknowledgementReasonBytes {
		return empty, fmt.Errorf("acknowledgement reason exceeds %d UTF-8 bytes: %w", maxQuarantineAcknowledgementReasonBytes, model.ErrInvalidInput)
	}
	q, err := s.store.QuarantineForAcknowledgement(ctx, eventID)
	if err != nil {
		return empty, fmt.Errorf("read acknowledgement candidate: %w", err)
	}
	maxJump := validator.DefaultMaxLamportJump
	if s.maxLamportJump != nil {
		maxJump = s.maxLamportJump()
	}
	if err = checkAcknowledgeable(ctx, s.store, q, maxJump); err != nil {
		return empty, fmt.Errorf("validate acknowledgement candidate: %w", err)
	}
	sum := sha256.Sum256([]byte(q.RawEvent))
	receipt := sqlite.QuarantineAcknowledgement{
		EventID: eventID, RawEventSHA256: hex.EncodeToString(sum[:]), Source: q.Source,
		Actor: actor, Reason: reason, AcknowledgedAt: s.clock().UTC().Format(time.RFC3339Nano),
	}
	result, err := s.store.RecordQuarantineAcknowledgement(ctx, q, receipt)
	if err != nil {
		return empty, fmt.Errorf("record quarantine acknowledgement: %w", err)
	}
	return QuarantineAcknowledgementResult{
		QuarantineAcknowledgement: quarantineAcknowledgementOutput(result.QuarantineAcknowledgement),
		AlreadyAcknowledged:       result.AlreadyAcknowledged,
	}, nil
}

func validateQuarantineAcknowledgement(q sqlite.QuarantinedEvent) error {
	if q.Source != "pull" && q.Source != "sweep" {
		return fmt.Errorf("only pulled invalid-node-id events can be acknowledged: %w", model.ErrInvalidInput)
	}
	var event model.SyncEvent
	if err := json.Unmarshal([]byte(q.RawEvent), &event); err != nil {
		return fmt.Errorf("decode retained event: %w", err)
	}
	// JSON text is UTF-8, so a retained event whose stored id holds invalid
	// bytes decodes with each such byte as U+FFFD (MTIX-187.7.6).
	if event.EventID != q.EventID && event.EventID != strings.Map(func(r rune) rune { return r }, q.EventID) {
		return fmt.Errorf("retained event id does not match quarantine: %w", model.ErrInvalidInput)
	}
	// Ingest rejects malformed envelopes before its PR153 node-id check.
	// Nil observations make the reference time irrelevant to this classification.
	ingestErr := validator.ValidateIngest(&event, time.Time{}, nil)
	// An orphaned dependent the clone quarantined (MTIX-95.37.1): the clone
	// wrote the marker reason, and the retained envelope is itself valid.
	if ingestErr == nil && strings.HasPrefix(q.Reason, sqlite.CloneOrphanReason) {
		return nil
	}
	if ingestErr == nil {
		return errNotRefusedForNodeID
	}
	if !errors.Is(ingestErr, validator.ErrInvalidNodeID) {
		return fmt.Errorf("retained event is not refused for an invalid node id: %w", model.ErrInvalidInput)
	}
	return nil
}

// checkAcknowledgeable is the whole eligibility rule: what the retained event
// alone decides (validateQuarantineAcknowledgement), and for a valid event the
// clone did not mark, whether a task it needs is missing here and nothing else
// refuses it (MTIX-112.17.16.54).
func checkAcknowledgeable(ctx context.Context, st *sqlite.Store, q sqlite.QuarantinedEvent, maxJump int64) error {
	refused := validateQuarantineAcknowledgement(q)
	if !errors.Is(refused, errNotRefusedForNodeID) {
		return refused
	}
	orphan, err := PulledEventNeedsMissingTask(ctx, st, q, maxJump)
	if err != nil {
		return err
	}
	if !orphan {
		return fmt.Errorf("retained event does not wait for a task missing here alone: %w", refused)
	}
	return nil
}

// PulledEventNeedsMissingTask reports whether the pulled event q stays
// unapplied here only because a task it needs is missing (MTIX-112.17.16.54).
// The checks a pull makes before the apply, the clock bound maxJump and then
// the envelope, are made again, so an event one of them refuses is no such
// event, whether its task is here or not.
func PulledEventNeedsMissingTask(ctx context.Context, st *sqlite.Store, q sqlite.QuarantinedEvent, maxJump int64) (bool, error) {
	orphan, err := st.QuarantinedPullOrphan(ctx, q, func(e *model.SyncEvent, localLamport int64) error {
		if err := validator.CheckIngestClock(e.LamportClock, localLamport, maxJump); err != nil {
			return err
		}
		return validator.ValidateIngest(e, time.Time{}, nil)
	})
	if err != nil {
		return false, fmt.Errorf("check for a missing task: %w", err)
	}
	return orphan, nil
}

// QuarantineAcknowledgeable reports whether the acknowledgement command accepts
// q now, by the same rule (MTIX-112.17.16.54). err is a failure reading the
// store, never a refusal. It does not grant a receipt or write data.
func QuarantineAcknowledgeable(ctx context.Context, st *sqlite.Store, q sqlite.QuarantinedEvent, maxJump int64) (bool, error) {
	if QuarantineAcknowledgementEligible(q) {
		return true, nil
	}
	if !errors.Is(validateQuarantineAcknowledgement(q), errNotRefusedForNodeID) {
		return false, nil
	}
	return PulledEventNeedsMissingTask(ctx, st, q, maxJump)
}

// QuarantineAcknowledgementEligible reports the part of the eligibility the
// retained event alone decides; QuarantineAcknowledgeable adds the part the
// store decides. It does not grant a receipt or write data.
func QuarantineAcknowledgementEligible(q sqlite.QuarantinedEvent) bool {
	return validateQuarantineAcknowledgement(q) == nil
}
