// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

//go:build faultinject && !windows

package faultinject

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/hyper-swe/mtix/internal/relay/segment"
	"github.com/hyper-swe/mtix/internal/testutil/hostguard"
	"github.com/stretchr/testify/require"
)

// relayFixtureSeed seeds every randomised fault offset in the relay fault
// suite (FR-21 section 11, MTIX-64.9.3). It is fixed so a failure replays;
// relaySeededRand logs it so the failing run names it.
const relayFixtureSeed = 20261124

// relayKillDeadline bounds every poll for a staged kill point.
const relayKillDeadline = 10 * time.Second

const (
	relayWriterID = "0123456789abcdef"
	relayReaderID = "fedcba9876543210"
)

// relaySeededRand returns the suite's deterministic source for a stream and
// logs its seed so a failing run can be replayed. Distinct salts give
// independent streams, so two fault sets never repeat each other's offsets
// (MTIX-64.9.3).
func relaySeededRand(t *testing.T, salt int64) *rand.Rand {
	t.Helper()
	t.Logf("relay fault seed: %d (stream %d)", relayFixtureSeed, salt)
	return rand.New(rand.NewSource(relayFixtureSeed + salt)) // #nosec G404 -- test determinism, not security
}

// relayRig is one publisher and one reader project sharing a relay directory
// on a temp dir (FR-21 section 6, MTIX-64.9.3). Both peers get isolated HOME
// and XDG_CONFIG_HOME so no host state is read.
type relayRig struct {
	writer, reader relayPeer
	dir, segments  string
}

// newRelayRig builds the two peers over a fresh relay with one-record
// segments, so each event is its own segment file and every offset in
// the stream is a segment boundary the tests can damage. The writer holds
// events titled event-0..event-(n-1) that are not yet published.
func newRelayRig(t *testing.T, events int) relayRig {
	t.Helper()
	rig := relayRig{
		writer: newRelayPeer(t, relayWriterID),
		reader: newRelayPeer(t, relayReaderID),
		dir:    t.TempDir(),
	}
	rig.segments = filepath.Join(rig.dir, "peers", relayWriterID, "segments")
	for i := 0; i < events; i++ {
		rig.writer.run(t, "create", fmt.Sprintf("event-%d", i))
	}
	rig.writer.run(t, "sync", "relay", "init", "--no-auth", rig.dir)
	for _, p := range []relayPeer{rig.writer, rig.reader} {
		p.run(t, "config", "set", "sync.relay.dir", rig.dir)
	}
	rig.writer.run(t, "config", "set", "sync.relay.max_segment_bytes", "1")
	return rig
}

// segPath is the on-disk path of the writer's segment number no.
func (r relayRig) segPath(no uint64) string {
	return filepath.Join(r.segments, segment.FileName(no))
}

// killAfter starts one real mtix process and SIGKILLs it as soon as ready
// reports the staged point, polling with a deadline instead of sleeping. A
// nil ready kills immediately after start. The process may finish before the
// kill lands; callers assert invariants that hold either way. The returned
// bool reports whether the kill signal was delivered to a live process.
func killAfter(t *testing.T, p relayPeer, ready func() bool, args ...string) bool {
	t.Helper()
	cmd := exec.Command(mtixBin, args...)
	cmd.Dir = p.project
	cmd.Env = append(hostguard.Environ(), p.env...)
	require.NoError(t, cmd.Start())
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	deadline := time.Now().Add(relayKillDeadline)
	for ready != nil && !ready() && time.Now().Before(deadline) {
		select {
		case <-exited:
			return false
		default:
			runtime.Gosched()
		}
	}
	select {
	case <-exited:
		return false
	default:
	}
	killErr := cmd.Process.Signal(syscall.SIGKILL)
	<-exited
	return killErr == nil
}

// relayPeerPosition is a reader's durable per-peer position as reported by
// `mtix sync relay status --json`.
type relayPeerPosition struct {
	Segment, RS uint64
	StallCode   string
}

// readerPosition returns the reader's ingested position for the publisher,
// read through the real status command (FR-21 section 8).
func readerPosition(t *testing.T, reader relayPeer) relayPeerPosition {
	t.Helper()
	var status struct {
		Peers []struct {
			ID      string `json:"peer_id"`
			Segment uint64 `json:"ingested_segment"`
			RS      uint64 `json:"ingested_rs"`
			Stall   string `json:"stall_code"`
		} `json:"peers"`
	}
	// runMtix combines stdout with trailing stderr diagnostics.
	raw := reader.run(t, "sync", "relay", "status", "--json")
	require.NoError(t, json.NewDecoder(bytes.NewReader(raw)).Decode(&status), "%s", raw)
	for _, peer := range status.Peers {
		if peer.ID == relayWriterID {
			return relayPeerPosition{Segment: peer.Segment, RS: peer.RS, StallCode: peer.Stall}
		}
	}
	return relayPeerPosition{}
}

// publishedRS is the writer's own published relay sequence from status.
func publishedRS(t *testing.T, writer relayPeer) uint64 {
	t.Helper()
	var status struct {
		PublishedRS uint64 `json:"published_rs"`
	}
	raw := writer.run(t, "sync", "relay", "status", "--json")
	require.NoError(t, json.NewDecoder(bytes.NewReader(raw)).Decode(&status), "%s", raw)
	return status.PublishedRS
}

// readerTitles returns every node title in the reader's store, with
// duplicates kept, so exactly-once is checkable.
func readerTitles(t *testing.T, reader relayPeer) []string {
	t.Helper()
	var list struct {
		Nodes []struct {
			Title string `json:"title"`
		} `json:"nodes"`
	}
	raw := reader.run(t, "list", "--json", "--limit", "1000")
	require.NoError(t, json.NewDecoder(bytes.NewReader(raw)).Decode(&list), "%s", raw)
	titles := make([]string, 0, len(list.Nodes))
	for _, n := range list.Nodes {
		titles = append(titles, n.Title)
	}
	return titles
}

// wantEventTitles lists event-0..event-(n-1).
func wantEventTitles(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("event-%d", i)
	}
	return out
}

// fileExists reports whether path exists, for staged-kill polling.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
