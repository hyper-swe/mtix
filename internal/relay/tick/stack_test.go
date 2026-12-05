// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package tick_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/model"
	"github.com/hyper-swe/mtix/internal/relay/keyring"
	"github.com/hyper-swe/mtix/internal/relay/lifecycle"
	"github.com/hyper-swe/mtix/internal/relay/metadata"
	"github.com/hyper-swe/mtix/internal/relay/tick"
	"github.com/hyper-swe/mtix/internal/store/sqlite"
	"github.com/stretchr/testify/require"
)

const (
	peerA = "0123456789abcdef"
	peerB = "fedcba9876543210"
)

var fixedTime = time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)

type relayRig struct {
	store    *sqlite.Store
	relayDir string
	keysDir  string
	made     int
}

func newRelay(t *testing.T, authenticated bool) *relayRig {
	t.Helper()
	root := t.TempDir()
	st, err := sqlite.New(filepath.Join(root, "store.db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })

	relayDir := filepath.Join(root, "relay")
	keysDir := filepath.Join(root, "keys")
	require.NoError(t, os.MkdirAll(relayDir, 0o700))

	_, err = lifecycle.Init(lifecycle.InitRequest{
		RelayDir: relayDir, KeysDir: keysDir,
		RelayID: "01a0238b-d7d5-77cc-95c6-98a472ed7803", CreatedAt: fixedTime, CreatedBy: peerA,
		Projects:      []metadata.Project{{Prefix: "PROJ", FirstEventHash: "aaaa"}},
		Authenticated: authenticated, Rand: rand.Reader,
	})
	require.NoError(t, err)
	return &relayRig{store: st, relayDir: relayDir, keysDir: keysDir}
}

func (r *relayRig) journal(t *testing.T, n int) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < n; i++ {
		r.made++
		id := "PROJ-" + string(rune('0'+r.made))
		require.NoError(t, r.store.CreateNode(ctx, &model.Node{
			ID: id, Project: "PROJ", Depth: 0, Seq: r.made, Title: id,
			Status: model.StatusOpen, Priority: model.PriorityMedium, Weight: 1.0,
			NodeType: model.NodeTypeStory, Creator: "t",
			ContentHash: model.ComputeContentHash(id, "", "", "", nil),
			CreatedAt:   fixedTime, UpdatedAt: fixedTime,
		}))
	}
}

func (r *relayRig) config() tick.StackConfig {
	return tick.StackConfig{
		Store: r.store, RelayDir: r.relayDir, KeysDir: r.keysDir,
		PeerID: peerA, Logger: slog.Default(),
	}
}

// TestOpen_BuildsBothHalvesFromTheMedium is the seam the CLI verb and
// the daemon phase both use. Two call sites building a relay by hand
// would drift, and the first thing to drift would be which mode the
// reader trusts.
func TestOpen_BuildsBothHalvesFromTheMedium(t *testing.T) {
	r := newRelay(t, true)
	r.journal(t, 2)

	stack, err := tick.Open(r.config())
	require.NoError(t, err)
	require.NotNil(t, stack.Publisher)
	require.NotNil(t, stack.Ingestor)
	require.True(t, stack.Relay.Authenticated)
	// Open resolves the root once (MTIX-321); t.TempDir() is under a
	// symlink on macOS, so the expectation names the resolved root.
	realDir, err := filepath.EvalSymlinks(r.relayDir)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(realDir, tick.PeersDirName), stack.PeersDir)

	res, err := stack.Pass(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, res.Published, "one pass publishes this peer's pending journal")

	// The peer's own directory was created for it.
	segDir := filepath.Join(r.relayDir, tick.PeersDirName, peerA, tick.SegmentsDirName)
	entries, err := os.ReadDir(segDir)
	require.NoError(t, err)
	require.NotEmpty(t, entries)
}

// TestOpen_TakesTheModeFromTheRelayNotTheCaller is the fail-closed rule
// applied every pass rather than only at attach: a peer cannot read a
// relay in a weaker mode than the relay was created in, because the
// mode is not the caller's to assert.
func TestOpen_TakesTheModeFromTheRelayNotTheCaller(t *testing.T) {
	t.Run("an authenticated relay", func(t *testing.T) {
		r := newRelay(t, true)
		stack, err := tick.Open(r.config())
		require.NoError(t, err)
		require.True(t, stack.Relay.Authenticated)
	})
	t.Run("an unauthenticated relay needs no keys at all", func(t *testing.T) {
		r := newRelay(t, false)
		cfg := r.config()
		cfg.KeysDir = filepath.Join(t.TempDir(), "absent")

		stack, err := tick.Open(cfg)
		require.NoError(t, err)
		require.False(t, stack.Relay.Authenticated)
	})
}

// TestOpen_AuthenticatedRelayWithoutItsKeyIsRefused stops a peer that
// would attach, publish nothing readable, and report no reason.
func TestOpen_AuthenticatedRelayWithoutItsKeyIsRefused(t *testing.T) {
	r := newRelay(t, true)
	cfg := r.config()
	cfg.KeysDir = filepath.Join(t.TempDir(), "absent")

	_, err := tick.Open(cfg)
	require.ErrorIs(t, err, keyring.ErrKeyAbsent)
}

// TestOpen_Refusals covers the ways a relay cannot be opened.
func TestOpen_Refusals(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*tick.StackConfig)
	}{
		{"no store", func(c *tick.StackConfig) { c.Store = nil }},
		{"peer id off grammar", func(c *tick.StackConfig) { c.PeerID = "NOPE" }},
		{"not a relay directory", func(c *tick.StackConfig) { c.RelayDir = c.KeysDir + "-absent" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRelay(t, true)
			cfg := r.config()
			tt.mutate(&cfg)
			_, err := tick.Open(cfg)
			require.Error(t, err)
		})
	}
}

// TestStack_TwoPeersConverge drives the whole pass end to end: one peer
// publishes, the other ingests, through the same constructor.
func TestStack_TwoPeersConverge(t *testing.T) {
	ctx := context.Background()
	a := newRelay(t, true)
	a.journal(t, 3)

	stackA, err := tick.Open(a.config())
	require.NoError(t, err)
	_, err = stackA.Pass(ctx)
	require.NoError(t, err)

	// A second peer shares the relay directory and its key.
	bStore, err := sqlite.New(filepath.Join(t.TempDir(), "b.db"), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = bStore.Close() })

	ringA, err := keyring.Load(a.keysDir)
	require.NoError(t, err)
	epoch, key, err := ringA.Current()
	require.NoError(t, err)
	keysB := filepath.Join(t.TempDir(), "keys-b")
	require.NoError(t, keyring.Write(keysB, epoch, key))

	stackB, err := tick.Open(tick.StackConfig{
		Store: bStore, RelayDir: a.relayDir, KeysDir: keysB,
		PeerID: peerB, Logger: slog.Default(),
	})
	require.NoError(t, err)

	res, err := stackB.Pass(ctx)
	require.NoError(t, err)
	require.Equal(t, 3, res.Ingest.Applied, "the second peer applies what the first published")

	node, err := bStore.GetNode(ctx, "PROJ-1")
	require.NoError(t, err)
	require.Equal(t, "PROJ-1", node.Title)

	t.Run("a tick-only peer converges on its next pass and nothing else is required", func(t *testing.T) {
		a.journal(t, 1)
		_, err := stackA.Pass(ctx)
		require.NoError(t, err)

		res, err := stackB.Pass(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, res.Ingest.Applied)
	})
}

// TestOpen_AuthenticatedRelayWithNoRecordedEpoch is an internally
// inconsistent record: it claims authentication and names no key.
func TestOpen_AuthenticatedRelayWithNoRecordedEpoch(t *testing.T) {
	r := newRelay(t, true)
	require.NoError(t, os.WriteFile(filepath.Join(r.relayDir, metadata.FileName), []byte(
		`{"format_version":1,"relay_id":"r","created_at":"2026-08-23T12:00:00Z",`+
			`"created_by":"0123456789abcdef","projects":[{"project_prefix":"PROJ","first_event_hash":"a"}],`+
			`"authenticated":true,"key_epochs":[],"retired_peers":[]}`), 0o600))

	_, err := tick.Open(r.config())
	require.ErrorIs(t, err, metadata.ErrRelayCorrupt)
}

// TestOpen_UnwritablePeerDirectoryIsReported surfaces a read-only
// medium at open rather than at the first append.
func TestOpen_UnwritablePeerDirectoryIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not constrain root")
	}
	r := newRelay(t, true)
	require.NoError(t, os.Chmod(r.relayDir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(r.relayDir, 0o700) })

	_, err := tick.Open(r.config())
	require.Error(t, err)
}

// vrig is a relay rig opened the way the CLI opens it: with a local dir for
// the verified copy (FR-21 5.6, MTIX-291.1).
type vrig struct {
	*relayRig
	local    string
	now      time.Time
	logs     *bytes.Buffer
	projects []metadata.Project
	marker   string
	stamped  bool
	auth     bool
	lockHook func()
}

func newVRig(t *testing.T, authenticated bool) *vrig {
	t.Helper()
	return &vrig{
		relayRig: newRelay(t, authenticated),
		local:    filepath.Join(t.TempDir(), "relay"),
		now:      fixedTime,
		logs:     &bytes.Buffer{},
		projects: []metadata.Project{{Prefix: "PROJ", FirstEventHash: "aaaa"}},
		auth:     authenticated,
	}
}

func (v *vrig) cfg() tick.StackConfig {
	c := v.config()
	c.Logger = slog.New(slog.NewTextHandler(v.logs, nil))
	c.LocalDir, c.RequireAuth = v.local, v.auth
	c.Now = func() time.Time { return v.now }
	c.Sleep = func(time.Duration) {}
	c.LocalProjects = func() ([]metadata.Project, error) { return v.projects, nil }
	c.CloneJoined = func() (string, bool, error) { return v.marker, v.stamped, nil }
	c.SaveLock = func() (func() error, error) {
		if v.lockHook != nil {
			v.lockHook()
		}
		return func() error { return nil }, nil
	}
	return c
}

func (v *vrig) mediumFile() string { return filepath.Join(v.relayDir, metadata.FileName) }

func (v *vrig) copyDoc(t *testing.T) (*metadata.Relay, metadata.Binding) {
	t.Helper()
	doc, bind, err := metadata.ReadVerified(v.local)
	require.NoError(t, err)
	return doc, bind
}

// recorded opens once so the verified copy exists, as after attach.
func (v *vrig) recorded(t *testing.T) {
	t.Helper()
	stack, err := tick.Open(v.cfg())
	require.NoError(t, err)
	require.Equal(t, metadata.SourceMedium, stack.MetaSource)
	v.copyDoc(t)
}

func (v *vrig) rotate(t *testing.T, keysDir string) {
	t.Helper()
	_, err := lifecycle.RotateKey(lifecycle.RotateRequest{
		RelayDir: v.relayDir, KeysDir: keysDir, FromRSByPeer: map[string]uint64{peerA: 1}, Rand: rand.Reader,
	})
	require.NoError(t, err)
}

// TestOpen_RefusedMedium_KeepsRunningFromTheCopy covers AC2: a corrupt, deleted
// (on a mounted relay) or symlinked relay.json no longer stops data flow.
func TestOpen_RefusedMedium_KeepsRunningFromTheCopy(t *testing.T) {
	tests := []struct {
		name     string
		damage   func(t *testing.T, v *vrig)
		wantCode string
	}{
		{"corrupt", func(t *testing.T, v *vrig) {
			require.NoError(t, os.WriteFile(v.mediumFile(), []byte("{not json"), 0o600))
		}, metadata.CodeMetaCorrupt},
		{"deleted on a mounted relay", func(t *testing.T, v *vrig) {
			require.NoError(t, os.Remove(v.mediumFile()))
		}, metadata.CodeMetaAbsent},
		{"symlinked", func(t *testing.T, v *vrig) {
			require.NoError(t, os.Remove(v.mediumFile()))
			require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), v.mediumFile()))
		}, metadata.CodeMetaSymlink},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := newVRig(t, true)
			v.recorded(t)
			v.journal(t, 2)
			tt.damage(t, v)

			stack, err := tick.Open(v.cfg())
			require.NoError(t, err)
			require.Equal(t, metadata.SourceVerifiedCopy, stack.MetaSource)
			require.NotNil(t, stack.MetaFallback)
			require.Equal(t, tt.wantCode, stack.MetaFallback.Code)
			require.Contains(t, v.logs.String(), "relay metadata fallback")
			require.Contains(t, v.logs.String(), "level=ERROR")
			res, err := stack.Pass(context.Background())
			require.NoError(t, err)
			require.Equal(t, 2, res.Published, "data keeps flowing from the copy")

			saved, err := tick.ReadMetaFallback(v.local)
			require.NoError(t, err)
			require.NotNil(t, saved)
			require.Equal(t, tt.wantCode, saved.Code)
		})
	}
}

// TestOpen_NoCopy_RefusedMedium_StaysFailClosed covers AC4: a peer with no
// recorded copy refuses a refused relay.json as before.
func TestOpen_NoCopy_RefusedMedium_StaysFailClosed(t *testing.T) {
	v := newVRig(t, true)
	require.NoError(t, os.WriteFile(v.mediumFile(), []byte("{not json"), 0o600))
	_, err := tick.Open(v.cfg())
	require.ErrorIs(t, err, metadata.ErrRelayCorrupt)
	_, _, readErr := metadata.ReadVerified(v.local)
	require.ErrorIs(t, readErr, metadata.ErrVerifiedAbsent)
}

// TestOpen_OtherRelayAtOtherDir_IsRefused covers AC2-F1: a relay with another
// id at a directory other than the bound one is never fallen back to.
func TestOpen_OtherRelayAtOtherDir_IsRefused(t *testing.T) {
	v := newVRig(t, true)
	v.recorded(t)

	// A relay with another id at the bound directory falls back loudly.
	replaceMedium(t, v, "01a0238b-d7d5-77cc-95c6-98a472ed9999")
	stack, err := tick.Open(v.cfg())
	require.NoError(t, err)
	require.Equal(t, metadata.SourceVerifiedCopy, stack.MetaSource)
	require.Equal(t, metadata.CodeMetaCorrupt, stack.MetaFallback.Code)

	// The same record at another directory is refused: nothing falls back.
	moved := filepath.Join(t.TempDir(), "moved")
	require.NoError(t, os.MkdirAll(moved, 0o700))
	doc, err := metadata.Read(v.relayDir)
	require.NoError(t, err)
	require.NoError(t, metadata.Write(moved, doc))
	cfg := v.cfg()
	cfg.RelayDir = moved
	_, err = tick.Open(cfg)
	require.ErrorIs(t, err, metadata.ErrBoundElsewhere)
}

// replaceMedium swaps relay.json for a valid record of another relay id.
func replaceMedium(t *testing.T, v *vrig, relayID string) {
	t.Helper()
	doc, err := metadata.Init(metadata.InitConfig{
		RelayID: relayID, CreatedAt: fixedTime, CreatedBy: peerA, Projects: v.projects, Authenticated: true,
	})
	require.NoError(t, err)
	require.NoError(t, os.Remove(v.mediumFile()))
	require.NoError(t, metadata.Write(v.relayDir, doc))
}

// TestOpen_ModeDiffersFromRequireAuth_IsRefused covers AC2-F3 on the medium and
// on the copy.
func TestOpen_ModeDiffersFromRequireAuth_IsRefused(t *testing.T) {
	v := newVRig(t, true)
	v.recorded(t)

	v.auth = false
	_, err := tick.Open(v.cfg())
	require.ErrorIs(t, err, lifecycle.ErrModeMismatch, "medium")

	require.NoError(t, os.WriteFile(v.mediumFile(), []byte("{not json"), 0o600))
	_, err = tick.Open(v.cfg())
	require.ErrorIs(t, err, lifecycle.ErrModeMismatch, "copy")
}

// TestOpen_NowRequiredWithLocalDir keeps the clock injected (design F23).
func TestOpen_NowRequiredWithLocalDir(t *testing.T) {
	v := newVRig(t, true)
	cfg := v.cfg()
	cfg.Now = nil
	_, err := tick.Open(cfg)
	require.ErrorContains(t, err, "Now is required")
}

// TestOpen_HandshakeMode covers AC2-N1: migration and rebind take Joiner mode
// only from a local clone-join fact, and a Full failure records nothing.
func TestOpen_HandshakeMode(t *testing.T) {
	diverged := []metadata.Project{{Prefix: "PROJ", FirstEventHash: "ffff"}}
	tests := []struct {
		name       string
		projects   []metadata.Project
		marker     string
		stamped    bool
		wantCopy   bool
		wantWarned bool
	}{
		{"legacy matching anchor records the copy", nil, "", false, true, false},
		{"legacy diverged anchor records no copy", diverged, "", false, false, true},
		{"clone-join marker records in Joiner mode", diverged, "01a0238b-d7d5-77cc-95c6-98a472ed7803", false, true, false},
		{"clone stamp rows without a marker record in Joiner mode", diverged, "", true, true, false},
		{"a marker for another relay uses Full mode", diverged, "01a0238b-d7d5-77cc-95c6-98a472ed9999", true, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := newVRig(t, true)
			if tt.projects != nil {
				v.projects = tt.projects
			}
			v.marker, v.stamped = tt.marker, tt.stamped

			stack, err := tick.Open(v.cfg())
			require.NoError(t, err, "a failed handshake never stops the pass on a healthy medium")
			require.Equal(t, metadata.SourceMedium, stack.MetaSource)
			_, _, readErr := metadata.ReadVerified(v.local)
			if tt.wantCopy {
				require.NoError(t, readErr)
			} else {
				require.ErrorIs(t, readErr, metadata.ErrVerifiedAbsent)
			}
			require.Equal(t, tt.wantWarned, bytes.Contains(v.logs.Bytes(), []byte("handshake failed")))
		})
	}
}

// TestOpen_RelayMovedDivergedAnchor_DoesNotRebind covers AC2-N1: the same relay
// at a new directory rebinds only after a passing handshake.
func TestOpen_RelayMovedDivergedAnchor_DoesNotRebind(t *testing.T) {
	v := newVRig(t, true)
	v.recorded(t)
	_, bound := v.copyDoc(t)

	moved := filepath.Join(t.TempDir(), "moved")
	require.NoError(t, os.MkdirAll(moved, 0o700))
	doc, err := metadata.Read(v.relayDir)
	require.NoError(t, err)
	require.NoError(t, metadata.Write(moved, doc))

	cfg := v.cfg()
	cfg.RelayDir = moved
	v.projects = []metadata.Project{{Prefix: "PROJ", FirstEventHash: "ffff"}}
	_, err = tick.Open(cfg)
	require.NoError(t, err)
	_, after := v.copyDoc(t)
	require.Equal(t, bound.RelayDir, after.RelayDir, "a Full failure rebinds nothing")

	v.projects = []metadata.Project{{Prefix: "PROJ", FirstEventHash: "aaaa"}}
	cfg = v.cfg()
	cfg.RelayDir = moved
	_, err = tick.Open(cfg)
	require.NoError(t, err)
	_, after = v.copyDoc(t)
	realMoved, err := filepath.EvalSymlinks(moved)
	require.NoError(t, err)
	require.Equal(t, realMoved, after.RelayDir, "a passing handshake rebinds")
}

// TestOpen_NewEpochWithoutKey_RunsFromTheCopyLoudly covers Q3, and a legal
// successor with the key refreshes the copy (Q1).
func TestOpen_NewEpochWithoutKey_RunsFromTheCopyLoudly(t *testing.T) {
	v := newVRig(t, true)
	v.recorded(t)
	v.rotate(t, filepath.Join(t.TempDir(), "other-keys"))

	stack, err := tick.Open(v.cfg())
	require.NoError(t, err)
	require.Equal(t, metadata.SourceVerifiedCopy, stack.MetaSource)
	require.Equal(t, metadata.CodeKeyAbsent, stack.MetaFallback.Code)
	require.Contains(t, stack.MetaFallback.Reason, "key epoch 2")
	doc, _ := v.copyDoc(t)
	cur, _ := doc.CurrentKeyEpoch()
	require.Equal(t, uint16(1), cur, "the copy is not refreshed without the key")
}

func TestOpen_LegalSuccessorWithKey_RefreshesTheCopy(t *testing.T) {
	v := newVRig(t, true)
	v.recorded(t)
	v.rotate(t, v.keysDir)

	stack, err := tick.Open(v.cfg())
	require.NoError(t, err)
	require.Equal(t, metadata.SourceMedium, stack.MetaSource)
	doc, bind := v.copyDoc(t)
	cur, _ := doc.CurrentKeyEpoch()
	require.Equal(t, uint16(2), cur)
	require.Equal(t, "tick", bind.SavedBy)
}

// TestOpen_StaleRefreshAfterConcurrentRotate_SkipsSave covers N8: a copy that
// moved past the read is a silent skip, not an error or a fallback.
func TestOpen_StaleRefreshAfterConcurrentRotate_SkipsSave(t *testing.T) {
	v := newVRig(t, true)
	v.recorded(t)
	v.rotate(t, v.keysDir)
	v.lockHook = func() {
		doc, bind, err := metadata.ReadVerified(v.local)
		require.NoError(t, err)
		ahead := *doc
		ahead.KeyEpochs = append([]metadata.KeyEpochBoundary(nil), doc.KeyEpochs...)
		require.NoError(t, ahead.AppendKeyEpoch(3, map[string]uint64{peerA: 9}))
		require.NoError(t, metadata.SaveVerified(v.local, &ahead, bind, metadata.SaveSuccessor))
	}

	stack, err := tick.Open(v.cfg())
	require.NoError(t, err)
	require.Equal(t, metadata.SourceMedium, stack.MetaSource)
	require.NotContains(t, v.logs.String(), "level=ERROR")
	require.NotContains(t, v.logs.String(), "level=WARN")
	_, statErr := os.Stat(filepath.Join(v.local, tick.MetaFallbackFile))
	require.ErrorIs(t, statErr, os.ErrNotExist)
	doc, _ := v.copyDoc(t)
	cur, _ := doc.CurrentKeyEpoch()
	require.Equal(t, uint16(3), cur, "the newer copy is kept")
}

// TestMigration_TwoProcesses_SecondSaveIsSuccessorOnly covers N5: a second
// process that finds a copy recorded meanwhile saves as a successor only.
func TestMigration_TwoProcesses_SecondSaveIsSuccessorOnly(t *testing.T) {
	v := newVRig(t, true)
	v.lockHook = func() {
		doc, err := metadata.Read(v.relayDir)
		require.NoError(t, err)
		resolved, err := filepath.EvalSymlinks(v.relayDir)
		require.NoError(t, err)
		require.NoError(t, metadata.SaveVerified(v.local, doc,
			metadata.Binding{RelayDir: resolved, SavedBy: "tick"}, metadata.SaveCreate))
		v.lockHook = nil
	}
	stack, err := tick.Open(v.cfg())
	require.NoError(t, err)
	require.Equal(t, metadata.SourceMedium, stack.MetaSource)
	require.NotContains(t, v.logs.String(), "level=WARN")
	v.copyDoc(t)
}

// TestOpen_ReadOnly_WritesNothing covers design F10: doctor never records.
func TestOpen_ReadOnly_WritesNothing(t *testing.T) {
	v := newVRig(t, true)
	cfg := v.cfg()
	cfg.ReadOnly = true
	_, err := tick.Open(cfg)
	require.NoError(t, err)
	_, _, readErr := metadata.ReadVerified(v.local)
	require.ErrorIs(t, readErr, metadata.ErrVerifiedAbsent, "no copy recorded read-only")

	v.recorded(t)
	require.NoError(t, os.WriteFile(v.mediumFile(), []byte("{not json"), 0o600))
	cfg = v.cfg()
	cfg.ReadOnly = true
	stack, err := tick.Open(cfg)
	require.NoError(t, err)
	require.NotNil(t, stack.MetaFallback)
	_, statErr := os.Stat(filepath.Join(v.local, tick.MetaFallbackFile))
	require.ErrorIs(t, statErr, os.ErrNotExist, "no meta-fallback.json read-only")
}

// TestOpen_FallbackRecord_CountsClearsAndThrottles covers design F14.
func TestOpen_FallbackRecord_CountsClearsAndThrottles(t *testing.T) {
	v := newVRig(t, true)
	v.recorded(t)
	good, err := os.ReadFile(v.mediumFile())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(v.mediumFile(), []byte("{not json"), 0o600))

	first, err := tick.Open(v.cfg())
	require.NoError(t, err)
	require.Equal(t, 1, first.MetaFallback.Passes)

	v.now = v.now.Add(5 * time.Second)
	again, err := tick.Open(v.cfg())
	require.NoError(t, err)
	require.Equal(t, 1, again.MetaFallback.Passes, "no rewrite inside a minute")

	v.now = v.now.Add(2 * time.Minute)
	later, err := tick.Open(v.cfg())
	require.NoError(t, err)
	require.Equal(t, 2, later.MetaFallback.Passes)
	require.Equal(t, fixedTime, later.MetaFallback.FirstAt)

	require.NoError(t, os.WriteFile(v.mediumFile(), good, 0o600))
	healthy, err := tick.Open(v.cfg())
	require.NoError(t, err)
	require.Equal(t, metadata.SourceMedium, healthy.MetaSource)
	_, statErr := os.Stat(filepath.Join(v.local, tick.MetaFallbackFile))
	require.ErrorIs(t, statErr, os.ErrNotExist, "recovery clears the record")
}
