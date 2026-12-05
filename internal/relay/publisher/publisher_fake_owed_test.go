// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package publisher_test

import (
	"context"

	"github.com/hyper-swe/mtix/internal/store/sqlite"
)

// The owed-row half of the publisher's Journal, for fakeJournal
// (MTIX-112.17.16.37.2). The fake journal's events carry no tasks, so no
// event of it is held and none is owed: every method answers empty and the
// fake publishes exactly as before the hold existed.

func (f *fakeJournal) RelayOrderSubjects(context.Context, []string) (map[string]sqlite.RelayOrderEvent, error) {
	return map[string]sqlite.RelayOrderEvent{}, nil
}

func (f *fakeJournal) RelayRootTasks(context.Context, int64, int64) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (f *fakeJournal) MarkRelayFramingHeld(context.Context, int64, []sqlite.RelayOwedRow) error {
	return nil
}

func (f *fakeJournal) HasRelayOwed(context.Context) (bool, error) { return false, nil }

func (f *fakeJournal) ReadRelayOwed(context.Context) ([]sqlite.RelayOwedRow, error) { return nil, nil }

func (f *fakeJournal) ReadRelayJournalEvents(context.Context, []string) ([]sqlite.RelayJournalEvent, error) {
	return nil, nil
}

func (f *fakeJournal) MarkRelayReleasing(context.Context, []string) error { return nil }

func (f *fakeJournal) RetireRelayOwed(context.Context, []string) error { return nil }

func (f *fakeJournal) CommitRelayRelease(context.Context, []string, uint16, uint64) error {
	return nil
}

func (f *fakeJournal) HasRelayOwedSubject(context.Context, []string) (bool, error) {
	return false, nil
}
