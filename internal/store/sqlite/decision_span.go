// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite

// decisionSpan opens a span around one decision-index write on the apply and
// write paths (MTIX-219.12 budgets). It is a no-op unless a test installed a
// span; a nil Store (a bare applier) has none.
//
// Spanned sites: syncApplier.dispatchAndIndex (each applied event),
// Store.maintainDecisions (write-transaction maintenance and the local
// baseline) and Store.CompleteDecisionCatchUpTx (end of a clone or pull).
// Deliberately unspanned: insertEmittedEvent (sync_emit.go), the local-emit
// index scan. The ADR-008 §3.3 budget is on clone and pull apply, which never
// emits, and that function has no Store to carry the span.
func (s *Store) decisionSpan() (stop func()) {
	if s == nil || s.decisionIndexSpan == nil {
		return func() {}
	}
	return s.decisionIndexSpan()
}
