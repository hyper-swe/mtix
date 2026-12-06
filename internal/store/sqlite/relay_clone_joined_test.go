// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package sqlite_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hyper-swe/mtix/internal/model"
)

const joinedRelayID = "01a0238b-d7d5-77cc-95c6-98a472ed7803"

func TestRelayCloneJoined_RecordReadClear_RoundTrips(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	got, err := s.RelayCloneJoined(ctx)
	require.NoError(t, err)
	require.Empty(t, got, "no marker reads as empty")

	require.NoError(t, s.RecordRelayCloneJoined(ctx, joinedRelayID))
	require.NoError(t, s.RecordRelayCloneJoined(ctx, joinedRelayID), "recording twice is an upsert")
	got, err = s.RelayCloneJoined(ctx)
	require.NoError(t, err)
	require.Equal(t, joinedRelayID, got)

	require.NoError(t, s.ClearRelayCloneJoined(ctx))
	require.NoError(t, s.ClearRelayCloneJoined(ctx), "clearing an absent marker is fine")
	got, err = s.RelayCloneJoined(ctx)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestRecordRelayCloneJoined_EmptyID_IsRefused(t *testing.T) {
	s := newTestStore(t)
	require.ErrorIs(t, s.RecordRelayCloneJoined(context.Background(), ""), model.ErrInvalidInput)
}

func TestHasRelayCloneStamp_OnlyAfterASeed(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	has, err := s.HasRelayCloneStamp(ctx)
	require.NoError(t, err)
	require.False(t, has)

	require.NoError(t, s.RecordRelayCloneJoined(ctx, joinedRelayID))
	has, err = s.HasRelayCloneStamp(ctx)
	require.NoError(t, err)
	require.False(t, has, "the marker is not a stamp row")

	require.NoError(t, s.SeedRelayCloneCursor(ctx, stampPeer, 0, 1))
	has, err = s.HasRelayCloneStamp(ctx)
	require.NoError(t, err)
	require.True(t, has)
}
